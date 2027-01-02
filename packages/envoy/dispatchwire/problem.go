// Package dispatchwire holds the Go type of an RFC 9457 refusal problem and its type URI. It
// imports the standard library alone, so a client links no package of the server by reading them.
package dispatchwire

import "strings"

// ProblemTypeBase is the base of a problem type URI (ProblemType).
const ProblemTypeBase = "https://cybermonklabs.github.io/legion/dispatch/reference/problems/"

// ProblemType is the type URI of the /api/v2 refusal code named code: ProblemTypeBase, then # and
// the code's name in lower case (QUERY_KEY_UNKNOWN is #query_key_unknown).
func ProblemType(code string) string {
	return ProblemTypeBase + "#" + strings.ToLower(code)
}

// Problem is a refusal as an RFC 9457 problem (application/problem+json). Type, Title,
// Status and Detail are the problem's members; Code and Error are Dispatch's code and message,
// Detail equal to Error. Input, Hint, Applied, Problems and Steps are extension members a refusal
// carries where it has them: Input names the one parameter or member of the request that the refusal
// is about, Applied says whether the refused write landed (yes, no, unknown, answer_lost or conflict),
// Problems lists each problem of a refused request, and Steps each step of a write of several. A
// refusal of a route can carry members of its own beside them, which its route's type declares.
type Problem struct {
	Type     string        `json:"type"`
	Title    string        `json:"title"`
	Status   int           `json:"status"`
	Detail   string        `json:"detail"`
	Code     string        `json:"code"`
	Error    string        `json:"error"`
	Input    string        `json:"input,omitempty"`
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
