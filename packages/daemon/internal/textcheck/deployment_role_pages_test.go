package textcheck

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// Three texts an operator reads count the moves back a hook may name, and each count is the
// loader's: config.readHookMoves takes a move only where plan.CanMoveBack takes it, so the number
// is how many pairs of phase.MovePairs that set takes, the pairs of a step of a role the
// deployment defines among them. Each text is read as prose (proseOf), so a comment's layout
// decides nothing.
func TestTheOperatorTextsCountTheMovesBackAHookMayName(t *testing.T) {
	moves := 0
	for _, pair := range phase.MovePairs() {
		from, to, _ := phase.ParsePair(pair)
		if plan.CanMoveBack(from, to) {
			moves++
		}
	}
	count := fmt.Sprintf("any other of the %d moves back a task's line can make", moves)
	for _, text := range []struct {
		path string
		want []string
	}{
		{path: "docs/site/src/content/docs/legion/concepts.md", want: []string{count}},
		{path: "docs/site/src/content/docs/legion/running-legion.md", want: []string{count}},
		{path: "deploy/kubernetes/daemon/legion.yaml.example", want: []string{count}},
	} {
		prose := proseOf(shippedText(t, text.path))
		for _, phrase := range text.want {
			if !strings.Contains(prose, phrase) {
				t.Errorf("%s omits %q", text.path, phrase)
			}
		}
	}
}

// proseOf is body with each line's leading white space and `#` marks taken off (the example's
// comments stand in two columns, each opened by a `#`), and every run of white space made one
// space.
func proseOf(body string) string {
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimLeft(line, " \t#")
	}
	return strings.Join(strings.Fields(strings.Join(lines, " ")), " ")
}
