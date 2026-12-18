package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/ryanzhangtianran/homie/internal/config"
	"github.com/ryanzhangtianran/homie/internal/ui"
)

func TestHeader(t *testing.T) {
	_, src := sandbox(t, "server")
	write(t, filepath.Join(src, ".homie.toml"), "[packages]\nx = \"gh:a/b\"\n", 0o644)
	h := summary()
	if h.mode != "synced" || !h.online {
		t.Fatalf("unexpected header state: %+v", h)
	}
	m := newModel()
	m.w, m.h = 120, 30
	m.head = h
	out := stripANSI(m.headerView())
	for _, want := range []string{"homie", "synced", "machine", "server", "packages", "0/1"} {
		if !strings.Contains(out, want) {
			t.Errorf("header missing %q:\n%s", want, out)
		}
	}
}

func TestStateDir(t *testing.T) {
	h, _ := sandbox(t, "server")
	want := filepath.Join(h, ".config", "homie")
	if got := config.StateDir(); got != want {
		t.Fatalf("default StateDir = %q, want %q", got, want)
	}
	custom := filepath.Join(h, "custom-state")
	t.Setenv("HOMIE_STATE", custom)
	if got := config.StateDir(); got != custom {
		t.Fatalf("override StateDir = %q, want %q", got, custom)
	}
}

func TestBoxesShareWidth(t *testing.T) {
	_, src := sandbox(t, "server")
	write(t, filepath.Join(src, ".homie.toml"), "[packages]\nx = \"gh:a/b\"\n", 0o644)
	want := ui.BoxWidth + 2
	for name, out := range map[string]string{
		"help": help(), "small": ui.Box("t", "x"),
		"table": ui.Box("t", ui.Columns([]string{"A", "B"}, [][]string{{"1", "2"}})),
	} {
		for _, l := range strings.Split(out, "\n") {
			if w := lipgloss.Width(l); w != want {
				t.Fatalf("%s: line width %d, want %d: %q", name, w, want, stripANSI(l))
			}
		}
	}
	if w := lipgloss.Width(strings.Split(ui.Box("t", strings.Repeat("y", 100)), "\n")[0]); w != 104 {
		t.Fatalf("box must grow for wide content, got %d", w)
	}
}

func TestTabs(t *testing.T) {
	seenID, seenKey, seenNum := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i, tab := range tabs {
		if tab.id == "" || tab.label == "" || tab.key == "" || tab.num != fmt.Sprintf("%d", i+1) {
			t.Fatalf("invalid tab %d: %+v", i, tab)
		}
		if seenID[tab.id] || seenKey[tab.key] || seenNum[tab.num] {
			t.Fatalf("duplicate tab metadata: %+v", tab)
		}
		seenID[tab.id], seenKey[tab.key], seenNum[tab.num] = true, true, true
	}
	var tm tea.Model = newModel()
	tm, _ = tm.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyTab})
	if tm.(model).tab != 1 {
		t.Fatalf("tab should advance to 1, got %d", tm.(model).tab)
	}
	tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("4")})
	if tm.(model).tab != 3 {
		t.Fatalf("key 4 should jump to tab 3, got %d", tm.(model).tab)
	}
	tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	if tabs[tm.(model).tab].id != "help" {
		t.Fatalf("key ? should jump to help, got %q", tabs[tm.(model).tab].id)
	}
}

// The full-screen view must fit any window: no line wider than it, never taller than it.
func TestLayoutFitsWindow(t *testing.T) {
	_, src := sandbox(t, "server")
	write(t, filepath.Join(src, ".homie.toml"), "[packages]\nx = \"gh:a/b\"\ny = \"gh:c/d\"\n", 0o644)
	write(t, filepath.Join(src, "dot_rc"), "x", 0o644)
	defer func(w int) { ui.BoxWidth = w }(ui.BoxWidth)

	for _, size := range [][2]int{{40, 14}, {60, 16}, {80, 24}, {100, 30}, {160, 50}, {240, 70}} {
		var tm tea.Model = newModel()
		tm, _ = tm.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		tm, _ = tm.Update(refreshHead())

		check := func(what string) {
			t.Helper()
			lines := strings.Split(tm.View(), "\n")
			if len(lines) > size[1] {
				t.Errorf("%dx%d %s: %d lines", size[0], size[1], what, len(lines))
			}
			for _, l := range lines {
				if w := lipgloss.Width(l); w > size[0] {
					t.Errorf("%dx%d %s: line %d wide: %q", size[0], size[1], what, w, stripANSI(l))
					break
				}
			}
		}

		m := tm.(model)
		tm, _ = tm.Update(loadOverview(m.session)())
		check("overview")

		tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
		m = tm.(model)
		tm, _ = tm.Update(loadFiles(m.session, m.innerW())())
		check("files")

		tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("3")})
		m = tm.(model)
		tm, _ = tm.Update(loadPackages(m.session, m.innerW())())
		check("packages")

		tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("5")})
		check("help")

		tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("4")})
		m = tm.(model)
		tm, _ = tm.Update(loadSettings(m.session)())
		check("settings")

		var cmd tea.Cmd
		tm, cmd = tm.Update(tea.KeyMsg{Type: tea.KeyEnter}) // first item: Machine opens a form
		if cmd == nil {
			t.Fatalf("%dx%d: enter on Machine returned nil cmd", size[0], size[1])
		}
		tm, _ = tm.Update(cmd())
		if tm.(model).form == nil {
			t.Fatalf("%dx%d: enter on Machine should open a form", size[0], size[1])
		}
		check("form")

		tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyEsc})
		if tm.(model).form != nil {
			t.Fatal("esc must close the form")
		}
	}
}

func TestStaleSessionIgnored(t *testing.T) {
	sandbox(t, "server")
	var tm tea.Model = newModel()
	tm, _ = tm.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	old := tm.(model).session
	tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("5")}) // help
	tm, _ = tm.Update(contentMsg{session: old, subtitle: "Old", body: "stale"})
	if tm.(model).subTit == "Old" {
		t.Fatal("stale session contentMsg should be ignored")
	}
}

// Overlapping captures must restore ui.Out and ui.BoxWidth without mixing output.
func TestOverlappingCaptures(t *testing.T) {
	slow := capture(1, "A", 50, "", func() error { time.Sleep(30 * time.Millisecond); ui.Say(ui.OK, "·", "a", "x"); return nil })
	later := capture(2, "B", 60, "", func() error { time.Sleep(60 * time.Millisecond); return nil })
	var wg sync.WaitGroup
	wg.Add(2)
	var a, b tea.Msg
	go func() { a = slow(); wg.Done() }()
	time.Sleep(10 * time.Millisecond)
	go func() { b = later(); wg.Done() }()
	wg.Wait()
	if ui.Out != io.Writer(os.Stdout) || ui.BoxWidth != 78 {
		t.Fatalf("shared output/width not restored: %T %d", ui.Out, ui.BoxWidth)
	}
	if !strings.Contains(a.(contentMsg).body, "a") || strings.Contains(b.(contentMsg).body, "a ") {
		t.Fatalf("reports mixed up: %q / %q", a.(contentMsg).body, b.(contentMsg).body)
	}
}
