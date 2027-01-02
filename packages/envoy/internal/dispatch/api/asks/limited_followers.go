package asks

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// LimitedFollowerDescription says in a route's description whom a limited member can make a follower.
const LimitedFollowerDescription = "A limited member, or an agent of theirs, can make only an agent a follower whose login names the project of the question or the thread, or, where that is in no project, one that they see. Any other id, one that no agent has included, is refused alike with 400 FOLLOWER_INPUT, also where that agent follows already."

// FollowerUnreachedRefusal is how a route declares the refusal of RefuseUnreachedFollower.
var FollowerUnreachedRefusal = apicode.Refusal{Condition: apicode.FollowerUnreached, Code: apicode.FollowerInput}

// RefuseUnreachedFollower refuses a new follower that what its limited writer says does not reach (access.WriterReachesSession).
// of reads the project of the question or the thread that the path of r names, and is asked for a limited member alone.
func RefuseUnreachedFollower(r *http.Request, q core.Queryer, session string, of core.ProjectResolver) error {
	viewer, limited := core.RestrictedPersonViewer(r.Context())
	if !limited {
		return nil
	}
	project, _, err := of(r.Context(), q, r)
	if err != nil {
		return fmt.Errorf("read the project of %s: %w", r.URL.Path, err)
	}
	reaches, err := access.WriterReachesSession(r.Context(), q, viewer, session, project)
	if err != nil {
		return err
	}
	if !reaches {
		named := "this project"
		if project == "" {
			named = "a project that you see"
		}
		return core.Errorf(apicode.FollowerInput, "what you write here doesn't reach session %s, so it can't follow this: "+
			"Dispatch knows no login of it that names %s", session, named)
	}
	return nil
}
