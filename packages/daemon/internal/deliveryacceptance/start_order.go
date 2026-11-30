package deliveryacceptance

import (
	"bufio"
	"bytes"
	"fmt"
	"regexp"
	"strings"
)

// StartOrderCases are dispatch://INFRA-6597's independent issue-order cases, in the order
// scripts/e2e/lib/issue-order.sh runs them; each is one subtest of TestDeliveredStartOrder and one
// checkpoint, `order-<case>`, of the run. c-start-now names the first four, c-guidance-now the
// last (INFRA-6597's verification).
var StartOrderCases = []string{"listed-order", "real-prerequisite", "order-unavailable", "stale-sequence", "architect-start"}

// The two modes of LEGION_DELIVERY_ORDER_MODE.
const (
	// IndependentMode runs the independent cases (StartOrderCases) through Stage 3's
	// STAGE3_SCENARIO=issue-order.
	IndependentMode = "independent"
	// ExplicitOrderMode is the activated merge-order cases (STAGE3_SCENARIO=issue-order-queue),
	// which need INFRA-6534's merge window evaluator and conflict worker and an approved queue test
	// repository.
	ExplicitOrderMode = "explicit-order"
)

// OrderMode is LEGION_DELIVERY_ORDER_MODE's mode: IndependentMode when it is empty, the value when
// it names a mode, and an error naming both otherwise.
func OrderMode(value string) (string, error) {
	switch value {
	case "", IndependentMode:
		return IndependentMode, nil
	case ExplicitOrderMode:
		return ExplicitOrderMode, nil
	}
	return "", fmt.Errorf("LEGION_DELIVERY_ORDER_MODE must be %s or %s, not %q", IndependentMode, ExplicitOrderMode, value)
}

// MissingConfiguration is each input Stage 3's issue-order run needs that env does not set, in a
// fixed order: the model route and what it needs, the production Envoy NATS the GitHub bridge
// subscribes on, and the command that prints the review App's key
// (scripts/e2e/stage3-devbox-workflow.sh's own header). Empty when nothing is missing.
func MissingConfiguration(env func(string) string) []string {
	var missing []string
	need := func(name string) {
		if strings.TrimSpace(env(name)) == "" {
			missing = append(missing, name)
		}
	}
	need("LEGION_E2E_MODEL_ROUTE")
	switch env("LEGION_E2E_MODEL_ROUTE") {
	case "gateway":
		need("LEGION_E2E_MODEL_GATEWAY_URL")
	case "key-file":
		need("LEGION_E2E_ANTHROPIC_KEY_FILE")
	}
	need("SMOKE_UPSTREAM_NATS")
	need("LEGION_E2E_REVIEW_APP_KEY_COMMAND")
	return missing
}

// SelectedCases is the cases among StartOrderCases that run's subtest element selects, matched as
// go test matches a subtest name: run is the -test.run pattern, its elements split on each slash
// outside brackets and parentheses, and the second element, unanchored, is matched against each
// case. A pattern with no second element selects every case; one whose second element matches no
// case is an error, so a selection that names nothing never reads as a run that passed.
func SelectedCases(run string) ([]string, error) {
	elements := splitRunPattern(run)
	if len(elements) < 2 || elements[1] == "" {
		return StartOrderCases, nil
	}
	pattern, err := regexp.Compile(elements[1])
	if err != nil {
		return nil, fmt.Errorf("the subtest pattern %q: %w", elements[1], err)
	}
	var selected []string
	for _, name := range StartOrderCases {
		if pattern.MatchString(name) {
			selected = append(selected, name)
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("the subtest pattern %q selects none of %s", elements[1], strings.Join(StartOrderCases, ", "))
	}
	return selected, nil
}

// splitRunPattern splits a -test.run pattern into its elements as go test does: on each slash
// that is outside brackets and parentheses.
func splitRunPattern(run string) []string {
	var elements []string
	depth, start := 0, 0
	for i, r := range run {
		switch r {
		case '[', '(':
			depth++
		case ']', ')':
			depth--
		case '/':
			if depth == 0 {
				elements = append(elements, run[start:i])
				start = i + 1
			}
		}
	}
	return append(elements, run[start:])
}

// Checkpoint is one checkpoint of a run as the driver printed it: begun (`== NAME`), passed
// (`ok NAME`), or failed with the reason its FAIL line gave (`FAIL NAME: REASON`).
type Checkpoint struct {
	Passed  bool
	Failure string
}

// Checkpoints reads a Stage 3 run's output into its checkpoints by name. A checkpoint begun and
// neither passed nor failed is present and not passed, with no reason: the run stopped in it.
func Checkpoints(output []byte) map[string]Checkpoint {
	checkpoints := map[string]Checkpoint{}
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "== "):
			checkpoints[strings.TrimPrefix(line, "== ")] = Checkpoint{}
		case strings.HasPrefix(line, "ok "):
			checkpoints[strings.TrimPrefix(line, "ok ")] = Checkpoint{Passed: true}
		case strings.HasPrefix(line, "FAIL "):
			name, reason, _ := strings.Cut(strings.TrimPrefix(line, "FAIL "), ": ")
			checkpoints[name] = Checkpoint{Failure: reason}
		}
	}
	return checkpoints
}
