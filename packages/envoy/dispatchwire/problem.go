// Package dispatchwire holds the Go types of Dispatch's /api/v2 answers and live-socket refusals
// that a client outside the server decodes. It imports the standard library alone, so a client
// links no package of the server by reading them.
package dispatchwire

import "strings"

// ProblemTypeBase is the docs-site page every /api/v2 refusal's type names an entry of: the
// generated page of problem types, one heading per code.
const ProblemTypeBase = "https://cybermonklabs.github.io/legion/dispatch/reference/problems/"

// ProblemType is the type URI of the /api/v2 refusal code named code: ProblemTypeBase and the
// anchor of the code's heading, its name in lower case (QUERY_KEY_UNKNOWN is #query_key_unknown).
func ProblemType(code string) string {
	return ProblemTypeBase + "#" + strings.ToLower(code)
}

// Problem is a /api/v2 refusal, an RFC 9457 problem (application/problem+json). Type, Title,
// Status and Detail are the problem's members; Code and Error are Dispatch's code and message,
// Detail equal to Error. Hint, Applied, Problems and Steps are extension members a refusal carries
// where it has them: Applied says whether the refused write landed (yes, no, unknown, answer_lost
// or conflict), Problems lists each problem of a refused request, and Steps each step of a write
// of several. A refusal of a route can carry members of its own beside them, which its route's
// type declares.
type Problem struct {
	Type     string        `json:"type"`
	Title    string        `json:"title"`
	Status   int           `json:"status"`
	Detail   string        `json:"detail"`
	Code     string        `json:"code"`
	Error    string        `json:"error"`
	Hint     string        `json:"hint,omitempty"`
	Applied  string        `json:"applied,omitempty"`
	Problems []string      `json:"problems,omitempty"`
	Steps    []ProblemStep `json:"steps,omitempty"`
}

// ProblemStep is one write of a refusal of several, as Problem's Steps lists them: the step, its
// Applied value, and the key it was sent under.
type ProblemStep struct {
	Step    string `json:"step"`
	Applied string `json:"applied"`
	Key     string `json:"key,omitempty"`
}

// QueryKeyUnknown is the /api/v2 refusal of a query key the route does not declare: the problem,
// the key, and every key the route declares, sorted.
type QueryKeyUnknown struct {
	Problem
	Key      string   `json:"key"`
	Declared []string `json:"declared"`
}
