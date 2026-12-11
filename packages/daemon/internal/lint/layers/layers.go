// Package layers defines the daemon's domain dependency order.
package layers

const DomainRoot = "github.com/sjawhar/legion/daemon/internal/domain/"

var Modules = map[string]int{
	"repos": 0, "mirror": 0, "checks": 0, "claims": 0, "pause": 0,
	"tree": 1, "ask": 2, "experiment": 2, "pullrequest": 2,
	"gate": 3, "review": 3, "plan": 4, "verdict": 4, "phase": 5,
	"admission": 6, "controller": 6, "issuepod": 6, "notices": 7, "readmodel": 7,
}
