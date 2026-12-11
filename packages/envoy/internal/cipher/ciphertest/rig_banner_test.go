package ciphertest

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRigBannerExportsUseCanonicalDecoder(t *testing.T) {
	t.Parallel()
	scripts, err := filepath.Abs(filepath.Join("..", "..", "..", "scripts"))
	if err != nil {
		t.Fatal(err)
	}
	for _, banner := range []string{"DEV_BROKER_BANNER", "DEV_STACK_BANNER", "DEV_AIRLOCK_BANNER"} {
		t.Run(banner, func(t *testing.T) {
			work := filepath.Join(t.TempDir(), "a reader's scratch")
			if err := os.Mkdir(work, 0o700); err != nil {
				t.Fatal(err)
			}
			owned := filepath.Join(t.TempDir(), "a rig's owned file")
			if err := os.WriteFile(owned, []byte("owned banner path\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(t.TempDir(), "an unsupported command ran")
			// The actual library supplies the markers, and Bash prints the same %q
			// path words as the launchers. No shell-encoded word is decoded by the test.
			const fixture = `. "$1/lib/rig-banner.sh" || exit
markers="$2[@]"
banner=("${!markers}")
printf '  export OWNED_FILE=before\n  export OUTSIDE=before\n'
printf '%s\n' "${banner[0]}"
printf '  export OWNED_FILE=%q\n  export PATH=%q:$PATH\n' "$3" "$3"
printf '%s\n' '  export PLAIN=plain-word' "  export SINGLE='single quoted word'" '  export DOUBLE="double quoted word"' "  export EMPTY=''" '  export DUPLICATE=first' '  export DUPLICATE=last' '  export UNCHANGED=kept'
printf -v command '$(: >%q)' "$4"
printf '  export SUBSTITUTION=%s\n  export UNCHANGED=%s\n' "$command" "$command"
printf '%s\n' "  export ANSI=\$'line\nvalue'"
if [ "$5" != incomplete ]; then
  printf '%s\n' "${banner[1]}"
fi
printf '  export OWNED_FILE=after\n  export OUTSIDE=after\n'
case "$5" in
  duplicate-opener) printf '%s\n' "${banner[0]}" ;;
  duplicate-block) printf '%s\n' "${banner[0]}" '  export DUPLICATE=other-block' "${banner[1]}" ;;
esac`
			for _, mode := range []string{"complete", "incomplete", "duplicate-opener", "duplicate-block"} {
				t.Run(mode, func(t *testing.T) {
					cmd := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-c", fixture, "rig-banner-fixture", scripts, banner, owned, marker, mode)
					cmd.Dir, cmd.Env = work, []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "HOME=" + work, "TMPDIR=" + work}
					text, err := cmd.Output()
					if err != nil {
						t.Fatalf("write banner fixture: %v", err)
					}
					values, ready, err := RigBannerExports(t.Context(), scripts, work, banner, string(text))
					switch mode {
					case "complete":
						if err != nil || !ready {
							t.Fatalf("complete banner: ready=%t err=%v", ready, err)
						}
						want := map[string]string{
							"OWNED_FILE": owned,
							"PATH":       owned + ":/usr/bin:/bin",
							"PLAIN":      "plain-word",
							"SINGLE":     "single quoted word",
							"DOUBLE":     "double quoted word",
							"EMPTY":      "",
							"DUPLICATE":  "last",
							"UNCHANGED":  "kept",
						}
						if !reflect.DeepEqual(values, want) {
							t.Fatal("decoded exports differ: paths/quotes/duplicates changed, or outside/unsupported exports were accepted")
						}
						raw, err := os.ReadFile(values["OWNED_FILE"])
						if err != nil || string(raw) != "owned banner path\n" {
							t.Fatal("decoded space/apostrophe path did not open the owned file")
						}
					case "incomplete":
						if err != nil || ready || len(values) != 0 {
							t.Fatalf("incomplete banner: ready=%t exports=%d err=%v", ready, len(values), err)
						}
					default:
						if err == nil || ready || len(values) != 0 {
							t.Fatalf("duplicate banner: ready=%t exports=%d err=%v", ready, len(values), err)
						}
					}
					if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("unsupported command substitution was evaluated or its marker could not be checked")
					}
					entries, err := os.ReadDir(work)
					if err != nil || len(entries) != 0 {
						t.Fatal("private banner snapshot was not removed")
					}
				})
			}
			values, ready, err := RigBannerExports(t.Context(), scripts, work, banner, "ordinary process output\n  export OUTSIDE=not-a-banner\n")
			if err != nil || ready || len(values) != 0 {
				t.Fatalf("no banner: ready=%t exports=%d err=%v", ready, len(values), err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, ready, err := RigBannerExports(ctx, scripts, work, banner, ""); !errors.Is(err, context.Canceled) || ready {
				t.Fatalf("canceled read: ready=%t err=%v", ready, err)
			}
		})
	}
}
