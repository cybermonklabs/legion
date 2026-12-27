package access

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

<<<<<<< 05a4f6ee
// RecipientActor builds the authenticated actor for a receiving registration credential.
func RecipientActor(sessionID, person string, projects []string, broker bool, heldTo string) model.Actor {
	credential := &model.Credential{Projects: slices.Clone(projects)}
	if broker {
		credential.Session = sessionID
	}
	actor := model.Actor{
		Kind:       "session",
		ID:         sessionID,
		Credential: credential,
	}
	if login := model.CanonicalLogin(person); login != "" {
		actor.Owner = &login
	}
	if heldTo != "" {
		actor.Project = &heldTo
	}
	return actor
}

// ViewerMayRead reports whether an already-resolved viewer may read an item with projects and parties.
func ViewerMayRead(viewer model.Viewer, projects, parties []string) bool {
	hasProject := false
	for _, project := range projects {
		if project == "" {
			continue
		}
		hasProject = true
		if !viewer.All && !slices.Contains(viewer.Sees, project) {
			return false
		}
	}
	if hasProject {
		return true
	}
	if viewer.All || viewer.Open {
		return true
	}
	return viewer.Person != "" && partyContainsPerson(parties, viewer.Person)
}

func partyContainsPerson(parties []string, person string) bool {
	canonical := model.CanonicalLogin(person)
	if canonical == "" {
		return false
	}
	for _, party := range parties {
		login, ok := strings.CutPrefix(party, "person:")
		if ok && model.CanonicalLogin(login) == canonical {
			return true
		}
	}
	return false
}

// RecipientMayRead judges an authenticated receiving credential against every stored project and
// party of an item using canonical Resolve.
func RecipientMayRead(ctx context.Context, q store.Queryer, credential model.Actor, projects, parties []string) (bool, error) {
	viewer, err := Resolve(ctx, q, credential)
	if err != nil {
		return false, err
	}
	return ViewerMayRead(viewer, projects, parties), nil
}

// RecipientAccessRequired reports whether the deployment currently has any private project or
// restricted member, without caching.
||||||| d853902591c6066fe414bd7f2036c97f2a665487
// RecipientAccessRequired reports whether the deployment currently has any private project or
// restricted member, without caching.
=======
// RecipientAccessRequired reports whether the deployment currently has a project that is private or
// being made private, or a restricted member, without caching.
>>>>>>> origin/legion/i19-e812
func RecipientAccessRequired(ctx context.Context, q store.Queryer) (bool, error) {
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select public.dispatch_privacy_active()
				or exists (select 1 from public.people where member_kind = 'restricted')
		`).Scan(&required)
	})
	return required, err
}

// RecipientMayReadStored evaluates the canonical row predicate in the same statement that resolves
// the receiving credential. The queryer must be the system pool or the item's write transaction.
func RecipientMayReadStored(ctx context.Context, q store.Queryer, credential model.Actor, table, id string) (bool, error) {
	identity, err := recipientRowIdentity(table)
	if err != nil {
		return false, err
	}
	if credential.Credential == nil {
		required, err := RecipientAccessRequired(ctx, q)
		return !required && err == nil, err
	}
	argument, err := CredentialArgument(credential)
	if err != nil {
		return false, err
	}
	predicate, err := store.RowSecurityPredicate(store.RowSecurityClasses, table, "item", store.RowSecurityViewer{
		Projects: `array(select jsonb_array_elements_text(recipient.viewer->'sees'))`,
		Open:     `(recipient.viewer->>'open')::boolean`,
		Parties:  `array_remove(array['person:' || (recipient.viewer->>'person')], null)`,
	})
	if err != nil {
		return false, err
	}
	var allowed bool
	err = store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `with recipient as (select `+ResolveArgumentSQL("$2")+` as viewer)
			select exists(select from public.`+table+` item cross join recipient
				where `+identity+` and (`+predicate+`))`, id, argument).Scan(&allowed)
	})
	return allowed, err
}

// RecipientStoredHasProject reports whether a stored row names any project.
func RecipientStoredHasProject(ctx context.Context, q store.Queryer, table, id string) (bool, error) {
	class, ok := store.RowSecurityClasses[table]
	if !ok || !class.Keyed() {
		return false, fmt.Errorf("recipient access: unsupported keyed table %q", table)
	}
	identity, err := recipientRowIdentity(table)
	if err != nil {
		return false, err
	}
	project := `item.` + class.KeyColumn() + ` is not null and item.` + class.KeyColumn() + ` <> ''`
	if class.Class == store.RowSecurityLink {
		if class.EachTarget {
			project += ` or exists(select from unnest(item.` + class.TargetColumn() + `) target where target is not null and target <> '')`
		} else {
			project += ` or (item.` + class.TargetColumn() + ` is not null and item.` + class.TargetColumn() + ` <> '')`
		}
	}
	var scoped bool
	err = store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select exists(select from public.`+table+` item where `+identity+` and (`+project+`))`, id).Scan(&scoped)
	})
	return scoped, err
}

func recipientRowIdentity(table string) (string, error) {
	switch table {
	case "issues":
		return `item.key = $1::text`, nil
	case "events":
		return `item.id = $1::text::bigint`, nil
	case "comments", "messages", "asks", "artifacts", "broadcasts", "delivery_intents", "definitions":
		return `item.id = $1::text::uuid`, nil
	default:
		return "", fmt.Errorf("recipient access: unsupported table %q", table)
	}
}
