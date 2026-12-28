package policywrite

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// ReasonProfileNameTaken is the profiles file's own reason for the same fault.
const ReasonProfileNameTaken = policy.ReasonProfileNameTaken

// takenNameProblems refuses a new profile under a name that something else has: a stored secret other
// than the profile's credential, or an entry of the profiles file whose source the policy store does not
// decide. A profile row takes its name from either at the next load (policy's serveFromRows), and nobody
// would ask the owner of what stops being served, since the change is of the author's own credential. A
// profile of the file is held to the same rule (policy.ReasonProfileNameTaken), with the same exception:
// a secret whose superseded-by tag names the profile's credential has given its name up.
//
// A name of neither form an agent-secret name has is refused before that. It equals no other name, and
// the load would still take it for one: a profile's own proxy kind is named without regard to case
// (policyrev.PrivateKindName), so carol_read would take the kind of the file's CAROL_READ.
//
// A profile the revision holds already keeps its name, so writing it again takes nothing. An access word
// of a dotted App is that App's name, whether a row of it is there or not. The refusal says that the name
// is taken and not whose it is.
func (s *Service) takenNameProblems(ctx context.Context, p *proposal, live, next index) ([]Problem, error) {
	var problems []Problem
	file := s.kinds()
	for _, row := range p.change.Put.Profiles {
		if _, held := live.profiles[row.Name]; held || row.Name == row.Credential {
			continue
		}
		if _, err := policy.NameToSlug(row.Name); err != nil {
			problems = append(problems, problem("profile", row.Name, ReasonProfileInvalid, "%s", err.Error()))
			continue
		}
		taken, name := false, row.Name
		if app, _, word := policy.WordName(name); word {
			if app == row.Credential {
				continue
			}
			_, taken = next.credentials[app]
			name = app
		}
		if entry := file.Lookup(row.Name); entry != nil {
			_, moved := next.credentials[entry.Source]
			taken = taken || !moved
		}
		if !taken && asksForNames(ctx) {
			if s.StoredSecret == nil {
				return nil, errors.New("the write path cannot read whether a stored secret has a profile's name")
			}
			stored, found, err := s.StoredSecret(ctx, name)
			if err != nil && !errors.Is(err, policy.ErrNameInvalid) {
				return nil, fmt.Errorf("read whether a stored secret has the name %s: %w", name, err)
			}
			taken = err == nil && found && stored.SupersededBy != row.Credential
		}
		if taken {
			problems = append(problems, problem("profile", row.Name, ReasonProfileNameTaken,
				"another secret or an entry of the profiles file has this name and would no longer be served by it: choose another name"))
		}
	}
	return problems, nil
}

// noNameRead marks a context in which takenNameProblems asks the secret store nothing.
type noNameRead struct{}

// withoutNameReads marks the checks whose answer the secret store's names cannot change: those under the
// head's lock, which the author's confirmation made a moment earlier and which every other change and an
// activation wait for, and those of a recorded change that is only shown. A secret stored under a
// profile's name after the confirmation is refused by the load, by name (policy's refuseTaken).
func withoutNameReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, noNameRead{}, true)
}

func asksForNames(ctx context.Context) bool {
	held, _ := ctx.Value(noNameRead{}).(bool)
	return !held
}
