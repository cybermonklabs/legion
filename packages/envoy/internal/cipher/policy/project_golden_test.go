package policy_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

func TestAPrivateProjectSecretTagOfAPublicProjectAnswersAsTheMergeBase(t *testing.T) {
	store, names := gridSecrets(func(s *memory.Secret) { s.Tags[policy.TagProject] = pubProject })
	loader := policytest.Loader(arnSourced{store}, gridService)
	loader.ProjectChecks = true
	set, err := loader.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// The comparison is blind unless the tag was read: a grid the loader refused whole would
	// answer ErrUnknownSecret in every cell, and one it loaded without the tag would prove nothing
	// about the tag.
	if len(set.Secrets) == 0 {
		t.Fatalf("the tagged grid loaded no secret (refused: %+v)", set.Refused)
	}
	for name, s := range set.Secrets {
		if s.Project != pubProject {
			t.Fatalf("%s loaded with Project %q, want %s: the grid must carry the tag it checks", name, s.Project, pubProject)
		}
	}
	compareWithMergeBase(t, gridAnswers(set, names, func(r policy.Requester) policy.Requester {
		r.ProjectStates = map[string]policy.ProjectState{pubProject: policy.ProjectPublic}
		return r
	}))
}
