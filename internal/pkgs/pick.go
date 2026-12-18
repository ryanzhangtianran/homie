package pkgs

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
)

var (
	archWords = map[string][]string{
		"amd64": {"x86_64", "amd64", "x64"},
		"arm64": {"aarch64", "arm64"},
	}
	// platforms nobody here runs, and files that are not the program itself
	foreign = []string{"darwin", "apple", "macos", "osx", "mac", "windows", "win64", "-win",
		"freebsd", "netbsd", "openbsd", "android", "illumos", "solaris", "dragonfly",
		"i686", "i386", "386", "armv", "armhf", "arm32", "arm-", "riscv", "s390", "ppc", "loong", "mips"}
	junk = []string{".sha", ".sig", ".asc", ".pem", ".sbom", ".json", ".txt", ".md", ".deb", ".rpm", ".apk",
		".exe", ".msi", ".pkg", ".dmg", ".appimage", ".xz", ".bz2", ".zst", ".7z", ".b3", ".vsix", ".whl", ".ps1", ".sh",
		"checksum", "installer", "source"}
)

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

func usableFormat(name string) bool {
	if strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tgz") || strings.HasSuffix(name, ".zip") {
		return true
	}
	ext := path.Ext(name) // a bare binary: no extension, or only version dots ("tool-1.2.3-linux_amd64")
	return ext == "" || strings.ContainsAny(ext, "-_")
}

// pickAsset chooses the Linux release asset for goarch by name. Names without an OS are taken as
// Linux builds (fnm-arm64.zip); musl beats glibc (runs on old distros).
func pickAsset(names []string, goarch string) (string, error) {
	other := archWords[map[string]string{"amd64": "arm64", "arm64": "amd64"}[goarch]]
	best, bestScore := "", 0
	for _, n := range names {
		l := strings.ToLower(n)
		if containsAny(l, junk) || containsAny(l, foreign) || !usableFormat(l) {
			continue
		}
		s := 0
		if strings.Contains(l, "linux") {
			s += 2
		}
		switch {
		case containsAny(l, archWords[goarch]):
			s += 4
		case containsAny(l, other):
			continue
		default:
			s++
		}
		if strings.Contains(l, "musl") {
			s++
		}
		if s > bestScore || s == bestScore && len(n) < len(best) {
			best, bestScore = n, s
		}
	}
	if best == "" {
		return "", fmt.Errorf("no release asset for linux/%s; set url = ... for this package", goarch)
	}
	return best, nil
}

var assetHref = regexp.MustCompile(`/releases/download/[^/"]+/([^"]+)"`)

// github and githubAPI are variables so tests can point them at a local server.
var github, githubAPI = "https://github.com", "https://api.github.com"

// listAssets reads asset names from the release page GitHub's UI uses (no token, no rate limit). That page is
// undocumented, so when it yields nothing the public API (60 requests/hour without a token) is the fallback.
func listAssets(repo, tag string) ([]string, error) {
	var names []string
	if data, err := get(github + "/" + repo + "/releases/expanded_assets/" + tag); err == nil {
		for _, m := range assetHref.FindAllSubmatch(data, -1) {
			names = append(names, string(m[1]))
		}
	}
	if len(names) > 0 {
		return names, nil
	}
	data, err := get(githubAPI + "/repos/" + repo + "/releases/tags/" + tag)
	if err != nil {
		return nil, err
	}
	var rel struct{ Assets []struct{ Name string } }
	if err := json.Unmarshal(data, &rel); err != nil {
		return nil, fmt.Errorf("%s release %s: %w", repo, tag, err)
	}
	for _, a := range rel.Assets {
		names = append(names, a.Name)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no assets in %s release %s", repo, tag)
	}
	return names, nil
}
