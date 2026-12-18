package pkgs

import (
	"os"
	"strings"
	"testing"
)

// testdata/*.txt are real asset lists of those projects' latest releases.
func TestPickAsset(t *testing.T) {
	want := map[string]map[string]string{
		"fnm":      {"amd64": "fnm-linux.zip", "arm64": "fnm-arm64.zip"},
		"starship": {"amd64": "starship-x86_64-unknown-linux-musl.tar.gz", "arm64": "starship-aarch64-unknown-linux-musl.tar.gz"},
		"fzf":      {"amd64": "fzf-0.74.5-linux_amd64.tar.gz", "arm64": "fzf-0.74.5-linux_arm64.tar.gz"},
		"ripgrep":  {"amd64": "ripgrep-15.2.0-x86_64-unknown-linux-musl.tar.gz", "arm64": "ripgrep-15.2.0-aarch64-unknown-linux-musl.tar.gz"},
		"uv":       {"amd64": "uv-x86_64-unknown-linux-musl.tar.gz", "arm64": "uv-aarch64-unknown-linux-musl.tar.gz"},
		"zoxide":   {"amd64": "zoxide-0.10.0-x86_64-unknown-linux-musl.tar.gz"},
		"atuin":    {"amd64": "atuin-x86_64-unknown-linux-musl.tar.gz", "arm64": "atuin-aarch64-unknown-linux-musl.tar.gz"},
		"bat":      {"amd64": "bat-v0.26.1-x86_64-unknown-linux-musl.tar.gz", "arm64": "bat-v0.26.1-aarch64-unknown-linux-musl.tar.gz"},
	}
	for pkg, cases := range want {
		data, err := os.ReadFile("testdata/" + pkg + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		names := strings.Fields(string(data))
		for arch, exp := range cases {
			if got, err := pickAsset(names, arch); got != exp {
				t.Errorf("%s %s: got %q (%v), want %q", pkg, arch, got, err, exp)
			}
		}
	}
	foreignAssets := []string{"tool-windows-amd64.zip", "tool-windows-amd64.exe", "tool-darwin-amd64.tar.gz", "tool-macos.zip"}
	if _, err := pickAsset(foreignAssets, "amd64"); err == nil {
		t.Error("expected non-linux assets to be ignored")
	}
}
