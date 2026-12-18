package main

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/ryanzhangtianran/homie/internal/config"
	"github.com/ryanzhangtianran/homie/internal/dotfiles"
	"github.com/ryanzhangtianran/homie/internal/pkgs"
	"github.com/ryanzhangtianran/homie/internal/ui"
)

// tabEntry defines a top-level tab in the horizontal navigation bar (Connaio style).
type tabEntry struct {
	id, label, key, num string
}

var tabs = []tabEntry{
	{"overview", "Overview", "o", "1"},
	{"files", "Files", "f", "2"},
	{"packages", "Packages", "p", "3"},
	{"settings", "Settings", "s", "4"},
	{"help", "Help", "?", "5"},
}

func fg(c lipgloss.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }

// formTheme strips the outer frame from ui.Theme because the workspace card provides the border.
func formTheme() *huh.Theme {
	t := *ui.Theme
	t.Form.Base = lipgloss.NewStyle()
	return &t
}

func menuLoop() error {
	if !config.Exists(config.SrcDir()) {
		repo := ""
		if err := ui.Ask(huh.NewInput().Title("No config repo yet").Description("GitHub repo to bind, e.g. you/dotfiles (empty = local only)").Value(&repo)); err != nil {
			return err
		}
		if err := dotfiles.Init(repo); err != nil {
			return err
		}
	}
	// no mouse mode: it would stop the terminal from selecting text to copy; pgup/pgdn scroll instead
	_, err := tea.NewProgram(newModel(), tea.WithAltScreen()).Run()
	return err
}

// listItem is a single row in a strictly column-aligned interactive list.
type listItem struct {
	label      string
	desc       string
	badge      string
	badgeColor lipgloss.Color
	value      string
}

// listView renders an optional header + divider and a scrollable, aligned selectable list.
type listView struct {
	header   string
	subtitle string
	items    []listItem
	cursor   int
	offset   int
	onSelect func(listItem) tea.Cmd
	onBack   func() tea.Cmd
}

type head struct {
	mode   string
	color  lipgloss.Color
	online bool
	parts  []part
}

type part struct {
	k, v string
	c    lipgloss.Color
}

type model struct {
	w, h    int
	tab     int
	session uint64 // monotonically incremented on tab switch so stale async results are ignored

	vp     viewport.Model
	list   *listView
	form   *huh.Form
	submit func() tea.Cmd
	subTit string // subtitle for active form or result view

	head head
	busy bool
}

type (
	contentMsg struct {
		session  uint64
		subtitle string
		body     string
		refresh  bool
	}
	listMsg struct {
		session uint64
		list    *listView
		refresh bool
	}
	formMsg struct {
		session  uint64
		subtitle string
		submit   func() tea.Cmd
		fields   []huh.Field
	}
	headMsg head
	doneMsg struct {
		session uint64
		title   string
		err     error
	}
)

func newModel() model {
	return model{
		head: head{mode: "loading", color: ui.Muted},
		vp:   viewport.New(0, 0),
		busy: true,
	}
}

func (m model) Init() tea.Cmd {
	return tea.Batch(refreshHead, loadOverview(m.session))
}

func refreshHead() tea.Msg { return headMsg(summary()) }

// --- Layout math (strict width & height invariants, matching Connaio) ---

func (m model) outerPadX() int {
	switch {
	case m.w >= 50:
		return 2
	case m.w >= 24:
		return 1
	default:
		return 0
	}
}

func (m model) frameW() int { return max(m.w-2*m.outerPadX(), 12) }

func (m model) topPad() int {
	if m.h >= 12 {
		return 1
	}
	return 0
}

func (m model) botPad() int {
	if m.h >= 12 {
		return 1
	}
	return 0
}

func (m model) tabGap() int {
	if m.h >= 14 {
		return 1
	}
	return 0
}

func (m model) cardOuterH() int {
	return max(m.h-m.topPad()-1-m.tabGap()-1-m.botPad(), 3)
}

func (m model) cardPadY() int {
	if m.cardOuterH() >= 8 {
		return 1
	}
	return 0
}

func (m model) cardPadX() int {
	if m.frameW() >= 36 {
		return 1
	}
	return 0
}

func (m model) cardBodyW() int { return max(m.frameW()-2-2*m.cardPadX(), 10) }

func (m model) gutter() int {
	if m.cardBodyW() >= 20 {
		return 2
	}
	return 0
}

func (m model) innerW() int { return max(m.cardBodyW()-2*m.gutter(), 8) }
func (m model) innerH() int { return max(m.cardOuterH()-2-2*m.cardPadY(), 1) }

func (m *model) layout() {
	vh := m.innerH()
	if m.subTit != "" && vh > 3 {
		vh = max(vh-2, 1)
	}
	m.vp.Width, m.vp.Height = m.innerW(), vh
	if m.form != nil {
		m.form = m.form.WithWidth(m.innerW())
	}
	if m.list == nil && m.form == nil && tabs[m.tab].id == "help" {
		m.vp.SetContent(renderHelp(m.innerW()))
	}
}

// --- Update loop ---

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.layout()
		return m, nil
	case headMsg:
		m.head = head(msg)
		return m, nil
	case contentMsg:
		if msg.session != m.session {
			return m, nil
		}
		m.busy, m.list, m.form, m.subTit = false, nil, nil, msg.subtitle
		m.layout()
		m.vp.SetContent(msg.body)
		m.vp.GotoTop()
		if msg.refresh {
			return m, refreshHead
		}
		return m, nil
	case listMsg:
		if msg.session != m.session {
			return m, nil
		}
		m.busy, m.list, m.form, m.subTit = false, msg.list, nil, ""
		if msg.refresh {
			return m, refreshHead
		}
		return m, nil
	case formMsg:
		if msg.session != m.session {
			return m, nil
		}
		m.busy, m.list = false, nil
		return m, m.openForm(msg.subtitle, msg.submit, msg.fields...)
	case doneMsg:
		if msg.session != m.session {
			return m, nil
		}
		body := fg(ui.OK).Bold(true).Render("✓ " + msg.title + " finished")
		if msg.err != nil && !errors.Is(msg.err, huh.ErrUserAborted) {
			body = errLine(msg.err)
		}
		m.busy, m.list, m.form, m.subTit = false, nil, nil, msg.title
		m.layout()
		m.vp.SetContent(body + "\n\n" + ui.Dim.Render("output was shown in the terminal · press Esc to go back"))
		m.vp.GotoTop()
		return m, refreshHead
	}

	if m.form != nil {
		return m.updateForm(msg)
	}

	if k, ok := msg.(tea.KeyMsg); ok {
		s := k.String()
		switch {
		case s == "ctrl+c" || s == "q":
			return m, tea.Quit
		case s == "tab" || s == "right" || s == "l":
			return m.switchTab((m.tab + 1) % len(tabs))
		case s == "shift+tab" || s == "left" || s == "h":
			if m.list != nil && m.list.onBack != nil {
				back := m.list.onBack
				return m.runStep(back)
			}
			return m.switchTab((m.tab + len(tabs) - 1) % len(tabs))
		case s == "esc":
			if m.list != nil && m.list.onBack != nil {
				back := m.list.onBack
				return m.runStep(back)
			}
			if m.list == nil && tabs[m.tab].id != "help" {
				return m.switchTab(m.tab)
			}
			return m, nil
		case s == "r":
			return m.switchTab(m.tab)
		default:
			if i := slices.IndexFunc(tabs, func(t tabEntry) bool { return t.key == s || t.num == s }); i >= 0 {
				return m.switchTab(i)
			}
		}

		if m.list != nil && !m.busy {
			switch s {
			case "up", "k":
				if len(m.list.items) > 0 {
					m.list.cursor = (m.list.cursor + len(m.list.items) - 1) % len(m.list.items)
				}
				return m, nil
			case "down", "j":
				if len(m.list.items) > 0 {
					m.list.cursor = (m.list.cursor + 1) % len(m.list.items)
				}
				return m, nil
			case "enter":
				if len(m.list.items) > 0 && m.list.onSelect != nil {
					it := m.list.items[m.list.cursor]
					onSelect := m.list.onSelect
					return m.runStep(func() tea.Cmd { return onSelect(it) })
				}
				return m, nil
			}
		}

		if m.list == nil && !m.busy && s == "enter" && tabs[m.tab].id != "help" {
			return m.switchTab(m.tab)
		}
	}

	var cmd tea.Cmd
	m.vp, cmd = m.vp.Update(msg)
	return m, cmd
}

func (m model) runStep(fn func() tea.Cmd) (tea.Model, tea.Cmd) {
	if m.busy {
		return m, nil
	}
	m.busy = true
	m.list = nil
	m.vp.SetContent(ui.Dim.Render("◌ working…"))
	return m, bg(fn)
}

func (m model) updateForm(msg tea.Msg) (tea.Model, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok {
		switch k.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "esc":
			m.form = nil
			return m.switchTab(m.tab)
		}
	}
	f, cmd := m.form.Update(msg)
	m.form = f.(*huh.Form)
	switch m.form.State {
	case huh.StateCompleted:
		submit := m.submit
		m.form, m.busy = nil, true
		m.vp.SetContent(ui.Dim.Render("◌ working…"))
		return m, tea.Batch(cmd, bg(submit))
	case huh.StateAborted:
		m.form = nil
		return m.switchTab(m.tab)
	}
	return m, cmd
}

func (m *model) openForm(subtitle string, submit func() tea.Cmd, fields ...huh.Field) tea.Cmd {
	m.subTit, m.submit = subtitle, submit
	m.form = huh.NewForm(huh.NewGroup(fields...)).WithTheme(formTheme()).WithShowHelp(false)
	m.layout()
	return m.form.Init()
}

// switchTab activates tabs[i] and begins loading its content immediately.
func (m model) switchTab(i int) (tea.Model, tea.Cmd) {
	m.tab = i
	m.session++
	m.form = nil
	m.list = nil
	m.subTit = ""
	sess := m.session
	id := tabs[i].id

	if id == "help" {
		m.busy = false
		m.layout()
		m.vp.SetContent(renderHelp(m.innerW()))
		m.vp.GotoTop()
		return m, nil
	}

	m.busy = true
	m.layout()
	m.vp.SetContent(ui.Dim.Render("◌ loading…"))
	m.vp.GotoTop()

	switch id {
	case "overview":
		return m, tea.Batch(refreshHead, loadOverview(sess))
	case "files":
		return m, tea.Batch(refreshHead, bg(func() tea.Cmd { return loadFiles(sess, m.innerW()) }))
	case "packages":
		return m, tea.Batch(refreshHead, bg(func() tea.Cmd { return loadPackages(sess, m.innerW()) }))
	case "settings":
		return m, tea.Batch(refreshHead, bg(func() tea.Cmd { return loadSettings(sess) }))
	}
	return m, nil
}

// --- Async helpers ---

func bg(step func() tea.Cmd) tea.Cmd {
	return func() tea.Msg {
		if c := step(); c != nil {
			return c()
		}
		return nil
	}
}

func showContent(sess uint64, subtitle, body string, refresh bool) tea.Cmd {
	return func() tea.Msg { return contentMsg{sess, subtitle, body, refresh} }
}

func showList(sess uint64, l *listView, refresh bool) tea.Cmd {
	return func() tea.Msg { return listMsg{sess, l, refresh} }
}

func showForm(sess uint64, subtitle string, submit func() tea.Cmd, fields ...huh.Field) tea.Cmd {
	return func() tea.Msg { return formMsg{sess, subtitle, submit, fields} }
}

// captureMu lets one report at a time point the shared ui.Out and ui.BoxWidth at itself:
// overlapping captures would otherwise restore each other's buffer permanently.
var captureMu sync.Mutex

// capture runs fn with ui.Out redirected to a buffer and returns the rendered contentMsg.
func capture(sess uint64, subtitle string, width int, emptyMsg string, fn func() error) tea.Cmd {
	return func() tea.Msg {
		captureMu.Lock()
		defer captureMu.Unlock()
		var b bytes.Buffer
		oldOut, oldWidth := ui.Out, ui.BoxWidth
		ui.Out, ui.BoxWidth = &b, max(width-2, 40)
		err := fn()
		ui.Out, ui.BoxWidth = oldOut, oldWidth
		if err != nil {
			return contentMsg{sess, subtitle, errLine(err), false}
		}
		body := strings.TrimRight(b.String(), "\n")
		if body == "" {
			if emptyMsg != "" {
				body = ui.Dim.Render(emptyMsg)
			} else {
				body = fg(ui.OK).Bold(true).Render("✓ done")
			}
		}
		return contentMsg{sess, subtitle, body, true}
	}
}

// --- Tab loaders ---

func loadOverview(sess uint64) tea.Cmd {
	return func() tea.Msg {
		changes, chErr := dotfiles.Changes()
		ps, _ := pkgs.Packages()
		installed := countInstalled(ps)

		filesVal := fg(ui.OK).Render("● up to date")
		applyBadge, applyColor := "", lipgloss.Color("")
		switch {
		case chErr != nil:
			filesVal = fg(ui.Err).Render("✗ " + chErr.Error())
		case len(changes) > 0:
			filesVal = fg(ui.Warn).Render(fmt.Sprintf("○ %d to apply", len(changes)))
			applyBadge = fmt.Sprintf("%d pending", len(changes))
			applyColor = ui.Warn
		}

		pkText := fmt.Sprintf("%d/%d installed", installed, len(ps))
		pkVal := fg(ui.OK).Render("● " + pkText)
		if installed < len(ps) {
			pkVal = fg(ui.Warn).Render("○ " + pkText)
			if applyBadge == "" {
				applyBadge = fmt.Sprintf("%d missing", len(ps)-installed)
				applyColor = ui.Warn
			}
		}

		header := renderKVRows([][2]string{
			{"Machine", fg(ui.Text).Render(config.Machine())},
			{"Files", filesVal},
			{"Packages", pkVal},
			{"Source", ui.Dim.Render(homeRel(config.SrcDir()))},
			{"Remote", ui.Dim.Render(remoteURL())},
			{"State", ui.Dim.Render(homeRel(config.StateDir()))},
		})

		items := []listItem{
			{label: "Update all", desc: "pull dotfiles, apply, and upgrade packages", value: "update"},
			{label: "Apply", desc: "write files and install missing packages", badge: applyBadge, badgeColor: applyColor, value: "apply"},
			{label: "Pull", desc: "update dotfiles only (git pull + apply)", value: "pull"},
			{label: "Push", desc: "commit and push dotfiles to GitHub", value: "push"},
		}
		return listMsg{
			session: sess,
			list: &listView{
				header: header,
				items:  items,
				onSelect: func(it listItem) tea.Cmd {
					return runFileAction(sess, it.value, 0)
				},
			},
		}
	}
}

func loadFiles(sess uint64, width int) tea.Cmd {
	changes, err := dotfiles.Changes()
	var header string
	badge, badgeColor := "", lipgloss.Color("")
	switch {
	case err != nil:
		header = errLine(err)
	case len(changes) == 0:
		header = fg(ui.OK).Bold(true).Render("● ") + fg(ui.Text).Render("Everything up to date")
	default:
		rows := make([][]string, len(changes))
		for i, c := range changes {
			st := "+ new"
			if c.State == "M" {
				st = "~ changed"
			}
			rows[i] = []string{st, "~/" + c.Path}
		}
		header = renderTable([]string{"STATE", "FILE"}, rows, func(col int, val string) string {
			if col == 0 {
				if strings.HasPrefix(val, "+") {
					return fg(ui.OK).Render(val)
				}
				return fg(ui.Warn).Render(val)
			}
			return fg(ui.Text).Render(val)
		})
		badge = fmt.Sprintf("%d pending", len(changes))
		badgeColor = ui.Warn
	}

	items := []listItem{
		{label: "Apply", desc: "write files and install missing packages", badge: badge, badgeColor: badgeColor, value: "apply"},
		{label: "Diff", desc: "line-by-line changes apply would make", value: "diff"},
		{label: "Add file", desc: "start managing a file under $HOME", value: "add"},
		{label: "Pull", desc: "update dotfiles only (git pull + apply)", value: "pull"},
		{label: "Push", desc: "commit and push dotfiles to GitHub", value: "push"},
	}
	return showList(sess, &listView{
		header: header,
		items:  items,
		onSelect: func(it listItem) tea.Cmd {
			return runFileAction(sess, it.value, width)
		},
	}, false)
}

func runFileAction(sess uint64, id string, width int) tea.Cmd {
	switch id {
	case "update":
		return runTerm(sess, "Update all", func() error { return run([]string{"update"}) })
	case "pull":
		return runTerm(sess, "Pull", func() error { return run([]string{"pull"}) })
	case "diff":
		return capture(sess, "Diff", width, "No differences.", dotfiles.Diff)
	case "apply":
		es, err := dotfiles.Changed()
		if err != nil || len(es) == 0 {
			return runTerm(sess, "Apply", dotfiles.Apply)
		}
		ok := false
		return showForm(sess, "Apply", func() tea.Cmd {
			if !ok {
				return showContent(sess, "Apply", ui.Dim.Render("nothing changed"), false)
			}
			return runTerm(sess, "Apply", dotfiles.Apply)
		}, huh.NewConfirm().Title(fmt.Sprintf("Apply %d file(s)?", len(es))).Description("Overwritten files are backed up automatically.").Value(&ok))
	case "add":
		p, tag := "", ""
		return showForm(sess, "Add file", func() tea.Cmd {
			if strings.HasPrefix(p, "~/") {
				p = config.Home() + p[1:]
			}
			return capture(sess, "Add file", width, "File added.", func() error { return dotfiles.Add(p, tag) })
		},
			huh.NewInput().Title("Path to add").Placeholder("~/.bashrc").Value(&p),
			huh.NewInput().Title("Only for machine/OS").Placeholder("empty = all").Value(&tag))
	case "push":
		msg := "update dotfiles"
		return showForm(sess, "Push", func() tea.Cmd {
			return runTerm(sess, "Push", func() error { return dotfiles.Push(msg) })
		}, huh.NewInput().Title("Commit message").Value(&msg))
	}
	return nil
}

func loadPackages(sess uint64, width int) tea.Cmd {
	ps, err := pkgs.Packages()
	var header string
	switch {
	case err != nil:
		header = errLine(err)
	case len(ps) == 0:
		header = ui.Dim.Render("No packages configured for this machine.")
	default:
		versions := pkgs.Versions()
		rows := make([][]string, len(ps))
		specMax := max(width-36, 20)
		for i, p := range ps {
			mark := "○ "
			if pkgs.Installed(p) {
				mark = "● "
			}
			ver := cmp.Or(versions[p.Name], "—")
			rows[i] = []string{mark + p.Name, ver, truncateText(p.Spec(), specMax)}
		}
		header = renderTable([]string{"PACKAGE", "VERSION", "SOURCE"}, rows, func(col int, val string) string {
			if col == 0 {
				if strings.HasPrefix(val, "● ") {
					return fg(ui.OK).Bold(true).Render("● ") + fg(ui.Text).Bold(true).Render(val[len("● "):])
				}
				return ui.Dim.Render("○ ") + fg(ui.Text).Render(val[len("○ "):])
			}
			return ui.Dim.Render(val)
		})
	}

	items := []listItem{
		{label: "Upgrade all", desc: "upgrade all release packages", value: "upgrade"},
		{label: "Check outdated", desc: "check GitHub for newer releases", value: "outdated"},
		{label: "Install / Reinstall", desc: "pick packages to install or rerun", value: "install"},
		{label: "Add package", desc: "append to .homie.toml and install", value: "add-pkg"},
		{label: "Uninstall", desc: "remove packages installed by homie", value: "uninstall"},
	}
	return showList(sess, &listView{
		header: header,
		items:  items,
		onSelect: func(it listItem) tea.Cmd {
			switch it.value {
			case "upgrade":
				return runTerm(sess, "Upgrade", func() error { return pkgs.Install(nil) })
			case "outdated":
				return capture(sess, "Outdated", width, "", pkgs.Outdated)
			case "add-pkg":
				name, spec := "", ""
				return showForm(sess, "Add package", func() tea.Cmd {
					return runTerm(sess, "Add package", func() error { return pkgs.AddPkg(name, spec) })
				},
					huh.NewInput().Title("Name").Placeholder("bat").Value(&name),
					huh.NewInput().Title("Spec").Description("gh:owner/repo or an install command").Placeholder("gh:sharkdp/bat").Value(&spec))
			case "install", "uninstall":
				uninstall := it.value == "uninstall"
				opts, err := pkgOptions(uninstall)
				if err != nil {
					return showContent(sess, it.label, ui.Dim.Render(err.Error()), false)
				}
				var picked []string
				return showForm(sess, it.label, func() tea.Cmd {
					if len(picked) == 0 {
						return showContent(sess, it.label, ui.Dim.Render("nothing picked"), false)
					}
					if uninstall {
						return capture(sess, "Uninstall", width, "", func() error { return pkgs.Uninstall(picked) })
					}
					return runTerm(sess, "Install", func() error { return pkgs.Install(picked) })
				}, huh.NewMultiSelect[string]().Title(it.label).Description("space to toggle, enter to confirm").Options(opts...).Value(&picked))
			}
			return nil
		},
	}, false)
}

func loadSettings(sess uint64) tea.Cmd {
	machine := config.Machine()
	themeName := ui.ThemeName()
	header := renderKVRows([][2]string{
		{"Machine", fg(ui.Text).Render(machine)},
		{"Theme", fg(ui.TitleColor).Render(themeName)},
		{"Version", fg(ui.Text).Render(version)},
		{"State", ui.Dim.Render(homeRel(config.StateDir()))},
	})
	items := []listItem{
		{label: "Machine", desc: "set this machine's name for ##variants", badge: machine, badgeColor: ui.Accent, value: "machine"},
		{label: "Theme", desc: "change the color scheme", badge: themeName, badgeColor: ui.TitleColor, value: "theme"},
		{label: "Self-update", desc: "update homie itself", badge: version, badgeColor: ui.Muted, value: "self-update"},
	}
	return showList(sess, &listView{
		header: header,
		items:  items,
		onSelect: func(it listItem) tea.Cmd {
			switch it.value {
			case "machine":
				name := config.Machine()
				return showForm(sess, "Machine", func() tea.Cmd {
					if err := config.SetMachine(name); err != nil {
						return showContent(sess, "Machine", errLine(err), false)
					}
					return showContent(sess, "Machine", fg(ui.OK).Bold(true).Render("✓ machine set to "+name), true)
				}, huh.NewInput().Title("Machine name").Description("selects ##variants, e.g. server").Value(&name))
			case "theme":
				opts := make([]huh.Option[string], len(ui.ThemeNames))
				for i, n := range ui.ThemeNames {
					opts[i] = huh.NewOption(n, n)
				}
				name := ui.ThemeName()
				return showForm(sess, "Theme", func() tea.Cmd {
					if err := ui.SetTheme(name); err != nil {
						return showContent(sess, "Theme", errLine(err), false)
					}
					return showContent(sess, "Theme", fg(ui.OK).Bold(true).Render("✓ theme set to "+name), true)
				}, huh.NewSelect[string]().Title("Color scheme").Options(opts...).Value(&name))
			case "self-update":
				return runTerm(sess, "Self-update", func() error { return run([]string{"self-update"}) })
			}
			return nil
		},
	}, false)
}

// pkgOptions lists this machine's packages for a multi-select; installedOnly is for uninstall.
func pkgOptions(installedOnly bool) ([]huh.Option[string], error) {
	ps, err := pkgs.Packages()
	if err != nil {
		return nil, err
	}
	var opts []huh.Option[string]
	for _, p := range ps {
		inst := pkgs.Installed(p)
		if installedOnly && !inst {
			continue
		}
		label := p.Name
		if inst {
			label += " ✓"
		}
		opts = append(opts, huh.NewOption(label, p.Name))
	}
	if len(opts) == 0 {
		return nil, errors.New("no packages")
	}
	return opts, nil
}

// --- Terminal handoff ---

// termRun hands the real terminal to fn (git may ask for a password, installers print progress),
// then waits for Enter so its output can be read before the full-screen view comes back.
type termRun func() error

func (f termRun) Run() error {
	err := f()
	if err != nil && !errors.Is(err, huh.ErrUserAborted) {
		ui.SayErr(err)
	}
	fmt.Print(ui.Dim.Render("\n↩ press Enter to go back to homie "))
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	return err
}
func (termRun) SetStdin(io.Reader)  {}
func (termRun) SetStdout(io.Writer) {}
func (termRun) SetStderr(io.Writer) {}

func runTerm(sess uint64, title string, fn func() error) tea.Cmd {
	return tea.Exec(termRun(fn), func(err error) tea.Msg { return doneMsg{sess, title, err} })
}

// --- View rendering (Connaio gh-dash / mihomo-tui layout) ---

func (m model) View() string {
	if m.w == 0 {
		return ""
	}
	padL := strings.Repeat(" ", m.outerPadX())
	var out []string
	if m.topPad() > 0 {
		out = append(out, strings.Repeat(" ", m.w))
	}
	out = append(out, padRight(padL+m.headerView(), m.w))
	if m.tabGap() > 0 {
		out = append(out, strings.Repeat(" ", m.w))
	}
	out = append(out, padRight(padL+m.tabsView(), m.w))
	for _, line := range strings.Split(m.cardView(), "\n") {
		out = append(out, padRight(padL+line, m.w))
	}
	if m.botPad() > 0 {
		out = append(out, strings.Repeat(" ", m.w))
	}
	for len(out) < m.h {
		out = append(out, strings.Repeat(" ", m.w))
	}
	return strings.Join(out[:m.h], "\n")
}

// headerView renders Brand on the left and status indicators on the right, inset 1 col inside the card edges.
func (m model) headerView() string {
	iw := max(m.frameW()-2, 8)
	left := fg(ui.TitleColor).Bold(true).Render("◆") + " " + fg(ui.Text).Bold(true).Render("homie")

	dot := "○"
	if m.head.online {
		dot = "●"
	}
	segs := []string{fg(m.head.color).Bold(true).Render(dot + " " + m.head.mode)}
	for _, p := range m.head.parts {
		segs = append(segs, ui.Dim.Render(p.k+" ")+fg(cmp.Or(p.c, ui.Text)).Render(p.v))
	}
	right := strings.Join(segs, "   ")

	lw := lipgloss.Width(left)
	rw := lipgloss.Width(right)
	var line string
	switch {
	case lw+2+rw <= iw:
		line = left + strings.Repeat(" ", iw-lw-rw) + right
	case lw+2 < iw:
		line = left + "  " + trim(right, iw-lw-2)
	default:
		line = trim(left, iw)
	}
	return " " + line + " "
}

// tabsView renders horizontal navigation tabs flush with the card width; windows cleanly if narrow.
func (m model) tabsView() string {
	fw := m.frameW()
	activeSt := lipgloss.NewStyle().Bold(true).Foreground(ui.Accent).Background(ui.Sel).Padding(0, 1)
	idleSt := lipgloss.NewStyle().Foreground(ui.Muted).Padding(0, 1)

	rendered := make([]string, len(tabs))
	widths := make([]int, len(tabs))
	total := 0
	for i, t := range tabs {
		if i == m.tab {
			rendered[i] = activeSt.Render(t.label)
		} else {
			rendered[i] = idleSt.Render(t.label)
		}
		widths[i] = lipgloss.Width(rendered[i])
		total += widths[i]
		if i > 0 {
			total++
		}
	}
	if total <= fw {
		return strings.Join(rendered, " ")
	}
	lo, hi := m.tab, m.tab
	used := widths[m.tab]
	avail := max(fw-4, widths[m.tab])
	for {
		expanded := false
		if hi+1 < len(tabs) && used+1+widths[hi+1] <= avail {
			hi++
			used += 1 + widths[hi]
			expanded = true
		}
		if lo-1 >= 0 && used+1+widths[lo-1] <= avail {
			lo--
			used += 1 + widths[lo]
			expanded = true
		}
		if !expanded {
			break
		}
	}
	var parts []string
	if lo > 0 {
		parts = append(parts, ui.Dim.Render("‹"))
	}
	parts = append(parts, rendered[lo:hi+1]...)
	if hi < len(tabs)-1 {
		parts = append(parts, ui.Dim.Render("›"))
	}
	return trim(strings.Join(parts, " "), fw)
}

// cardView renders the main rounded workspace card.
func (m model) cardView() string {
	bw, iw, ih, g := m.cardBodyW(), m.innerW(), m.innerH(), m.gutter()
	borderColor := ui.Border
	if m.form != nil {
		borderColor = ui.Accent
	}

	var body string
	switch {
	case m.form != nil:
		var lines []string
		if m.subTit != "" && ih > 3 {
			lines = append(lines, renderSubHeader(m.subTit, "Esc cancel", iw), "")
		}
		lines = append(lines, strings.Split(m.form.View(), "\n")...)
		body = indentLines(lines, g, bw, ih)
	case m.list != nil:
		body = m.list.render(bw, iw, ih, g)
	default:
		var lines []string
		if m.subTit != "" && ih > 3 {
			lines = append(lines, renderSubHeader(m.subTit, "Esc back", iw), "")
		}
		wrapped := lipgloss.NewStyle().Width(iw).Render(m.vp.View())
		lines = append(lines, strings.Split(wrapped, "\n")...)
		body = indentLines(lines, g, bw, ih)
	}

	st := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Padding(m.cardPadY(), m.cardPadX()).
		Width(m.frameW() - 2).
		Height(m.cardOuterH() - 2)
	return st.Render(body)
}

func indentLines(lines []string, gutter, bw, h int) string {
	pad := strings.Repeat(" ", gutter)
	out := make([]string, 0, h)
	for i := 0; i < len(lines) && len(out) < h; i++ {
		if lines[i] == "" {
			out = append(out, strings.Repeat(" ", bw))
		} else {
			out = append(out, padRight(pad+lines[i], bw))
		}
	}
	for len(out) < h {
		out = append(out, strings.Repeat(" ", bw))
	}
	return strings.Join(out, "\n")
}

func renderSubHeader(leftText, hint string, w int) string {
	l := fg(ui.Text).Bold(true).Render(leftText)
	r := ui.Dim.Render(hint)
	lw, rw := lipgloss.Width(l), lipgloss.Width(r)
	if lw+2+rw <= w {
		return l + strings.Repeat(" ", w-lw-rw) + r
	}
	return trim(l, w)
}

// render draws a strictly column-aligned list inside bw×h, with ▎ placed in the left gutter so
// header text, divider, selected rows, and unselected rows all start on the exact same column.
func (l *listView) render(bw, iw, h, gutter int) string {
	pad := strings.Repeat(" ", gutter)
	var top []string

	reserve := min(len(l.items), 4)
	if l.subtitle != "" {
		reserve += 2
	}
	if l.header != "" {
		hlines := strings.Split(l.header, "\n")
		maxHeader := h - reserve - 3 // blank + divider + blank
		if maxHeader > 0 {
			if len(hlines) > maxHeader {
				if maxHeader == 1 {
					hlines = []string{ui.Dim.Render(fmt.Sprintf("%d lines (resize to view)", len(hlines)))}
				} else {
					extra := len(hlines) - (maxHeader - 1)
					hlines = append(append([]string{}, hlines[:maxHeader-1]...), ui.Dim.Render(fmt.Sprintf("… +%d more", extra)))
				}
			}
			for _, hl := range hlines {
				top = append(top, padRight(pad+hl, bw))
			}
			top = append(top, "", padRight(pad+fg(ui.Border).Render(strings.Repeat("─", iw)), bw), "")
		}
	}
	if l.subtitle != "" {
		hint := ""
		if l.onBack != nil {
			hint = "Esc back"
		}
		top = append(top, padRight(pad+renderSubHeader(l.subtitle, hint, iw), bw), "")
	}

	avail := max(h-len(top), 1)
	step := 1
	if avail >= 10 && len(l.items) > 1 {
		step = 2
	}
	visible := avail
	if step == 2 {
		visible = (avail + 1) / 2
	}
	if len(l.items) > visible {
		if l.cursor < l.offset {
			l.offset = l.cursor
		}
		if l.cursor >= l.offset+visible {
			l.offset = l.cursor - visible + 1
		}
	} else {
		l.offset = 0
	}

	maxLabel := 0
	for _, it := range l.items {
		maxLabel = max(maxLabel, lipgloss.Width(it.label))
	}
	labelCol := min(maxLabel+3, max(iw/2, 12))

	lines := append([]string{}, top...)
	end := min(l.offset+visible, len(l.items))
	for i := l.offset; i < end && len(lines) < h; i++ {
		if step == 2 && i > l.offset {
			lines = append(lines, "")
			if len(lines) >= h {
				break
			}
		}
		lines = append(lines, renderListRow(l.items[i], i == l.cursor, labelCol, iw, bw, gutter))
	}
	return fitLines(lines, bw, h)
}

func renderListRow(it listItem, selected bool, labelCol, iw, bw, gutter int) string {
	badgeW := lipgloss.Width(it.badge)
	labelW := lipgloss.Width(it.label)

	rightBudget := 0
	if badgeW > 0 {
		rightBudget = badgeW + 2
	}
	descBudget := max(iw-labelCol-rightBudget, 0)
	desc := truncateText(it.desc, descBudget)

	label := truncateText(it.label, max(labelCol-1, 1))
	labelW = lipgloss.Width(label)
	padAfterLabel := max(labelCol-labelW, 1)
	used := labelW + padAfterLabel + lipgloss.Width(desc)
	padBeforeBadge := max(iw-used-badgeW, 0)

	if selected {
		bgSt := lipgloss.NewStyle().Background(ui.Sel)
		pSt := bgSt.Foreground(ui.Accent).Bold(true)
		lSt := bgSt.Foreground(ui.Accent).Bold(true)
		dSt := bgSt.Foreground(ui.Text)
		bSt := bgSt.Foreground(cmp.Or(it.badgeColor, ui.Accent)).Bold(true)
		prefix := ""
		if gutter >= 2 {
			prefix = pSt.Render("▎ ")
		}
		row := prefix +
			lSt.Render(label) +
			bgSt.Render(strings.Repeat(" ", padAfterLabel)) +
			dSt.Render(desc) +
			bgSt.Render(strings.Repeat(" ", padBeforeBadge)) +
			bSt.Render(it.badge)
		if rem := bw - lipgloss.Width(row); rem > 0 {
			row += bgSt.Render(strings.Repeat(" ", rem))
		}
		return trim(row, bw)
	}

	bSt := fg(cmp.Or(it.badgeColor, ui.Muted))
	row := strings.Repeat(" ", gutter) +
		fg(ui.Text).Render(label) +
		strings.Repeat(" ", padAfterLabel) +
		ui.Dim.Render(desc) +
		strings.Repeat(" ", padBeforeBadge) +
		bSt.Render(it.badge)
	return padRight(row, bw)
}

func fitLines(lines []string, w, h int) string {
	out := make([]string, 0, h)
	for i := 0; i < len(lines) && len(out) < h; i++ {
		out = append(out, padRight(lines[i], w))
	}
	for len(out) < h {
		out = append(out, strings.Repeat(" ", w))
	}
	return strings.Join(out, "\n")
}

// --- Formatting helpers ---

func renderKVRows(rows [][2]string) string {
	maxK := 0
	for _, r := range rows {
		maxK = max(maxK, lipgloss.Width(r[0]))
	}
	lines := make([]string, len(rows))
	for i, r := range rows {
		pad := strings.Repeat(" ", maxK-lipgloss.Width(r[0])+4)
		lines[i] = ui.Dim.Render(r[0]) + pad + r[1]
	}
	return strings.Join(lines, "\n")
}

func renderTable(headers []string, rows [][]string, styleCell func(col int, val string) string) string {
	cols := len(headers)
	for _, r := range rows {
		cols = max(cols, len(r))
	}
	widths := make([]int, cols)
	for i, h := range headers {
		widths[i] = max(widths[i], lipgloss.Width(h))
	}
	for _, r := range rows {
		for i, c := range r {
			widths[i] = max(widths[i], lipgloss.Width(c))
		}
	}
	var lines []string
	if len(headers) > 0 {
		var b strings.Builder
		for i, h := range headers {
			b.WriteString(ui.Dim.Bold(true).Render(h))
			if i < len(headers)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-lipgloss.Width(h)+3))
			}
		}
		lines = append(lines, b.String())
	}
	for _, r := range rows {
		var b strings.Builder
		for i, c := range r {
			b.WriteString(styleCell(i, c))
			if i < len(r)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-lipgloss.Width(c)+3))
			}
		}
		lines = append(lines, b.String())
	}
	return strings.Join(lines, "\n")
}

func renderHelp(w int) string {
	keys := [][2]string{
		{"Tab / ← →", "switch tabs (1–5 or o f p s ?)"},
		{"↑ ↓ / j k", "move selection or scroll"},
		{"Enter / Esc", "confirm or refresh / back or cancel"},
		{"r", "refresh current tab"},
		{"q", "quit"},
	}
	var cmds [][2]string
	for _, s := range helpSections {
		for _, r := range s.rows {
			if len(r) >= 2 {
				cmds = append(cmds, [2]string{r[0], r[1]})
			}
		}
	}
	col := 0
	for _, r := range keys {
		col = max(col, lipgloss.Width(r[0]))
	}
	for _, r := range cmds {
		col = max(col, lipgloss.Width(r[0]))
	}
	format := func(rows [][2]string) string {
		lines := make([]string, len(rows))
		for i, r := range rows {
			pad := strings.Repeat(" ", col-lipgloss.Width(r[0])+4)
			lines[i] = fg(ui.Accent).Render(r[0]) + pad + fg(ui.Text).Render(r[1])
		}
		return strings.Join(lines, "\n")
	}
	div := fg(ui.Border).Render(strings.Repeat("─", max(w, 8)))
	return fg(ui.Text).Bold(true).Render("Shortcuts") + "\n\n" +
		format(keys) + "\n\n" +
		div + "\n\n" +
		fg(ui.Text).Bold(true).Render("CLI") + "  " + ui.Dim.Render("homie <command>") + "\n\n" +
		format(cmds)
}

func errLine(err error) string {
	msg := strings.TrimSpace(err.Error())
	first, detail, hasDetail := strings.Cut(msg, "\n")
	out := fg(ui.Err).Bold(true).Render("✗ ") + fg(ui.Err).Render(first)
	if hasDetail {
		detail = strings.TrimSpace(detail)
		out += "\n" + ui.Dim.Render("  "+strings.ReplaceAll(detail, "\n", "\n  "))
	}
	return out
}

func trim(s string, w int) string { return lipgloss.NewStyle().MaxWidth(w).Render(s) }

func padRight(s string, w int) string {
	s = trim(s, w)
	if d := w - lipgloss.Width(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

func truncateText(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= maxW {
		return s
	}
	if maxW == 1 {
		return "…"
	}
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if w+rw > maxW-1 {
			break
		}
		b.WriteRune(r)
		w += rw
	}
	b.WriteRune('…')
	return b.String()
}

// --- Summary helpers ---

func summary() head {
	h := head{mode: "synced", color: ui.OK, online: true}
	if es, err := dotfiles.Changed(); err != nil {
		h.mode, h.color, h.online = "error", ui.Err, false
	} else if len(es) > 0 {
		h.mode, h.color, h.online = fmt.Sprintf("%d to apply", len(es)), ui.Warn, false
	}
	ps, _ := pkgs.Packages()
	n := countInstalled(ps)
	pkColor := lipgloss.Color("")
	if n < len(ps) {
		pkColor = ui.Warn
	}
	h.parts = []part{
		{k: "machine", v: config.Machine()},
		{k: "packages", v: fmt.Sprintf("%d/%d", n, len(ps)), c: pkColor},
	}
	return h
}

func countInstalled(ps []config.Pkg) int {
	n := 0
	for _, p := range ps {
		if pkgs.Installed(p) {
			n++
		}
	}
	return n
}

func remoteURL() string {
	if out, err := exec.Command("git", "-C", config.SrcDir(), "remote", "get-url", "origin").Output(); err == nil {
		if s := strings.TrimSpace(string(out)); s != "" {
			return s
		}
	}
	return "not bound"
}

func homeRel(p string) string {
	r := dotfiles.Rel(p)
	if r == "." {
		return "~"
	}
	if r != "" && !strings.HasPrefix(r, "..") {
		return "~/" + r
	}
	return p
}
