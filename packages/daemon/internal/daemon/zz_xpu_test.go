package daemon

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestXPUnlabelled(t *testing.T) {
	t.Parallel()
	part, _ := strconv.Atoi(os.Getenv("XPU_PART"))
	parts, _ := strconv.Atoi(os.Getenv("XPU_PARTS"))
	alphabet := []string{"U", "UP", "L", "LT", "T", "Ts", "P", "Ps", "O", "V", "Ln", "Ll", "Nb", "Nc"}
	var histories [][]string
	var grow func(so []string)
	grow = func(so []string) {
		if slices.Contains(so, "U") || slices.Contains(so, "UP") {
			histories = append(histories, slices.Clone(so))
		}
		if len(so) == 3 {
			return
		}
		for _, code := range alphabet {
			grow(append(slices.Clone(so), code))
		}
	}
	grow(nil)
	n := 0
	for _, begins := range []string{"member", "loose", "own", "own/queued", "free/queued", "linked", "linked/queued"} {
		for _, codes := range histories {
			start := genBegins(begins)
			if _, ok := genRuns(start, codes); !ok {
				continue
			}
			for _, order := range []string{"between", "mode:ddr", "mode:ddL", "mode:dxD", "mode:dLL"} {
				if n++; n%parts != part {
					continue
				}
				t.Run(begins+" "+strings.Join(codes, ".")+" "+order, func(t *testing.T) {
					t.Parallel()
					start := genBegins(begins)
					steps, _ := genRuns(start, codes)
					g := newGenRig(t, start)
					g.read(order, steps)
					got := genFinish(g)
					t.Logf("GEN|xpu|%s|%s|%s|%+v", begins, strings.Join(codes, "."), order, got)
				})
			}
		}
	}
	t.Logf("GENCOUNT|xpu|%d of them in %d parts", n, parts)
}
