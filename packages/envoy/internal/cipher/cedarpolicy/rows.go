package cedarpolicy

import (
	"fmt"
	"slices"

	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// requestFields is every attribute of context.target Cipher's schema declares, sorted. A policy
// that reads context.target whole reads any of them, so it answers this list.
var requestFields = []string{"googleScope", "graphqlFields", "graphqlType", "host", "method", "operation", "path", "repository", "requestType"}

// RequestFields is the attributes of context.target the policy reads, sorted and each once. It is
// what the policy says about one request, and so what it cannot say about a token Cipher hands to
// a session and never sees used again: a profile behind no proxy kind is decided once, at its
// grant, and no condition on a method, a path or a request type holds afterwards.
//
// A has test counts as a read, as an access does: both make the policy's answer depend on that
// field. It reads the parsed tree and never the text, so spacing, comments and parentheses change
// nothing. A policy that reads context.target in a form this cannot take apart answers every
// field, which is the safe side of the one rule that matters here: a reader is told that the
// policy may limit a request by anything, rather than being told it limits nothing.
func (p Policy) RequestFields() []string {
	found := map[string]bool{}
	whole := false
	for _, condition := range p.tree().Conditions {
		xast.Inspect(xast.NewNode(condition.Body), func(n xast.IsNode) bool {
			var arg xast.IsNode
			var name types.String
			switch x := n.(type) {
			case xast.NodeTypeAccess:
				arg, name = x.Arg, x.Value
			case xast.NodeTypeHas:
				arg, name = x.Arg, x.Value
			default:
				return true
			}
			switch {
			case attribute(arg, "context", "target"):
				found[string(name)] = true
			case attribute(n, "context", "target"):
				// context.target reached as a value of its own, which this cannot take apart.
				whole = true
			default:
				return true
			}
			return false
		})
	}
	if whole {
		return slices.Clone(requestFields)
	}
	fields := make([]string, 0, len(found))
	for name := range found {
		fields = append(fields, name)
	}
	slices.Sort(fields)
	return fields
}

// ResourceScope is the entity type and id a policy's resource scope names, and two empty strings
// where it names no one entity (`resource`, `resource is Credential`, `resource is Profile`). The
// write path reads it to say which credentials a policy covers, and so whose approval it waits
// for: a scope that names none covers every credential row.
func (p Policy) ResourceScope() (entityType, id string) {
	entity := scopedEntity(p.tree().Resource)
	return string(entity.Type), string(entity.ID)
}

// PrincipalScope is the entity type and id a policy's principal scope names, and two empty
// strings where it names no one entity (`principal`, `principal is Person`). The write path reads
// it to say in a person's words whom a permit is for; a permit that names none is for every
// principal its conditions admit, which is what the two empty strings mean and never that it is
// for nobody.
func (p Policy) PrincipalScope() (entityType, id string) {
	entity := scopedEntity(p.tree().Principal)
	return string(entity.Type), string(entity.ID)
}

// ActionScope is the one action a policy's action scope names, and "" where it names none or
// names several. A policy that names several is read as naming an unknown action, which is the
// safe side of every rule that turns on which action a policy is for.
func (p Policy) ActionScope() string {
	entity := scopedEntity(p.tree().Action)
	if entity.Type != "Action" {
		return ""
	}
	return string(entity.ID)
}

// ReadsProjectFacts reports whether any condition of the policy reads a project fact: the
// principal's projects or private-list standing, or the resource's project, project state or
// project channels. The entity builder fills none of them for an account principal on the account
// actions, so the write path refuses an authored policy on those actions that reads one, rather
// than deciding it against facts nobody resolved.
func (p Policy) ReadsProjectFacts() bool {
	found := false
	for _, condition := range p.tree().Conditions {
		xast.Inspect(xast.NewNode(condition.Body), func(n xast.IsNode) bool {
			switch {
			case attribute(n, "principal", "projects"), attribute(n, "principal", "listsPrivate"),
				attribute(n, "resource", "project"), attribute(n, "resource", "projectState"),
				attribute(n, "resource", "projectChannels"):
				found = true
			}
			return !found
		})
	}
	return found
}

// NamesPrincipals reports whether the policy names who it is for: a principal in its scope, or a
// principal entity in a condition, which is the form the converted requesters condition takes. A
// permit that names none admits every principal its other conditions admit.
func (p Policy) NamesPrincipals() bool {
	if scopedEntity(p.tree().Principal).Type != "" {
		return true
	}
	found := false
	for _, condition := range p.tree().Conditions {
		if condition.Condition != xast.ConditionWhen {
			continue
		}
		xast.Inspect(xast.NewNode(condition.Body), func(n xast.IsNode) bool {
			if id, ok := literal[types.EntityUID](n); ok {
				switch id.Type {
				case "Person", "Group", "Service", "Workload", "WorkloadGroup":
					found = true
				}
			}
			return !found
		})
	}
	return found
}

// ParsePolicyUnchecked parses a policy text and leaves the strict validation out, for a reader of
// rows that are stored already.
func ParsePolicyUnchecked(id, text string) (Policy, error) {
	return parsePolicy(id, text, nil)
}

// CheckCredentialEntity refuses a credential row the strict validator does not read as the
// Credential entity this schema declares. The row is built through the same path a decision
// builds it (credentialAttributes), so a schema this builder has outgrown refuses the write
// rather than storing rows a decision cannot read.
func CheckCredentialEntity(row policyrev.CredentialRow) error {
	id, attributes, accounts := credentialEntity(row)
	return checkEntity(validatorEntity, id, attributes, nil, accounts)
}

// CheckProfileEntity refuses a profile row the strict validator does not read as the Profile
// entity this schema declares. A Profile carries its credential's attributes, as the entity
// builder writes it, so the credential it names is read here too.
func CheckProfileEntity(row policyrev.ProfileRow, credential policyrev.CredentialRow) error {
	if row.Credential != credential.Name {
		return fmt.Errorf("profile %q names credential %q, and the credential given is %q", row.Name, row.Credential, credential.Name)
	}
	parent, attributes, accounts := credentialEntity(credential)
	if err := checkEntity(validatorEntity, parent, attributes, nil, accounts); err != nil {
		return err
	}
	attributes["credential"] = types.String(credential.Name)
	return checkEntity(validatorEntity, uid("Profile", row.Name), attributes, []types.EntityUID{parent}, accounts)
}

// credentialEntity is the Credential entity id, its attributes and the GitHubAccount entities its
// accounts name, as (*Compiled).entities builds them for a decision. The project state of a
// checked row is none: a row holds a project key, and the state of that project belongs to one
// request, not to the row.
func credentialEntity(row policyrev.CredentialRow) (types.EntityUID, types.RecordMap, types.EntityMap) {
	accounts := types.EntityMap{}
	return uid("Credential", row.Name), credentialAttributes(row.Attributes, "none", accounts), accounts
}

func validatorEntity(e types.Entity) error {
	v, err := loadValidator()
	if err != nil {
		return err
	}
	return v.Entity(e)
}

// checkEntity validates one entity and every entity its attributes name. validate is a parameter
// so that a test can drop the validation and show that the faulty rows this check refuses are
// stored without it.
func checkEntity(validate func(types.Entity) error, id types.EntityUID, attributes types.RecordMap, parents []types.EntityUID, named types.EntityMap) error {
	if validate == nil {
		return nil
	}
	entity := types.Entity{UID: id, Attributes: types.NewRecord(attributes), Parents: types.NewEntityUIDSet(parents...)}
	if err := validate(entity); err != nil {
		return fmt.Errorf("%s: %w", id, err)
	}
	for _, named := range named {
		if err := validate(named); err != nil {
			return fmt.Errorf("%s: %w", named.UID, err)
		}
	}
	return nil
}
