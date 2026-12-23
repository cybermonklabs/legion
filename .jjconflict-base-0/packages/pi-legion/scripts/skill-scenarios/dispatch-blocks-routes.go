// This file belongs to the skill-scenario rig, not Dispatch. dispatch-blocks.ts adds it to the
// routes package through go build -overlay. A round-trip route absent from the case's api package
// reaches the router's own fallback, as routes.mount wires it in router.go. For an /api/ path,
// staticHandler answers the reserved-path refusal without reading the store or dashboard files.

package routes

import (
	"net/http"
	"net/http/httptest"
)

// SkillScenariosUnmatched answers a POST to an absent round-trip route through staticHandler,
// the fallback mount registers at "/" (router.go), including its status, headers and body.
func SkillScenariosUnmatched(pattern string) (int, http.Header, []byte) {
	answer := httptest.NewRecorder()
	(&router{}).staticHandler(answer, httptest.NewRequest(http.MethodPost, pattern, nil))
	return answer.Code, answer.Header(), answer.Body.Bytes()
}
