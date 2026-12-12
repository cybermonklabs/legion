package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// fixtureItem contains the canonical identity and provenance checked at every fixture boundary.
type fixtureItem struct {
	SourceID, ID, SourceSHA256 string
	Author                     model.Actor
	CreatedAt                  time.Time
}

func readFixtureItem(field, sourceID, id string, actor model.Actor, at time.Time, source *string, digest *string) (fixtureItem, error) {
	var item fixtureItem
	var err error
	if item.SourceID, err = importedUUID(field+".source_id", sourceID); err != nil {
		return item, err
	}
	if item.ID, err = importedUUID(field+".id", id); err != nil {
		return item, err
	}
	if item.Author, err = validateFixtureActor(field+".author", actor); err != nil {
		return item, err
	}
	if err := validateFixtureTime(field+".created_at", at); err != nil {
		return item, err
	}
	item.CreatedAt = at.UTC()
	if digest != nil {
		item.SourceSHA256 = strings.ToLower(*digest)
		if err := readFixtureSource(field, source, item.SourceSHA256); err != nil {
			return item, err
		}
	}
	return item, nil
}

func validateFixtureActor(field string, actor model.Actor) (model.Actor, error) {
	if strings.TrimSpace(actor.ID) == "" {
		return model.Actor{}, errorf(apicode.ArtifactInput, "%s names its id", field)
	}
	switch actor.Kind {
	case "user", "session", "system":
	default:
		return model.Actor{}, errorf(apicode.ArtifactInput, "%s.kind is user, session or system", field)
	}
	return actor.Recorded(), nil
}

func validateFixtureTime(field string, at time.Time) error {
	if at.IsZero() || !at.Equal(at.Truncate(time.Microsecond)) {
		return errorf(apicode.ArtifactInput, "%s must be a nonzero timestamp in whole microseconds", field)
	}
	return nil
}

// readFixtureSource checks the common source/digest shape. DeriveFixtureItemBody verifies the
// bytes once, before it parses references; fields preflighted together use verifyFixtureSource.
func readFixtureSource(field string, source *string, digest string) error {
	if source == nil || !isSHA256Hex(digest) {
		return errorf(apicode.ArtifactInput, "%s names its source bytes and fixed SHA-256 digest (64 hex digits)", field)
	}
	return nil
}

func verifyFixtureSource(field string, source *string, digest string) error {
	if err := readFixtureSource(field, source, digest); err != nil {
		return err
	}
	if got := itemblocks.BodySHA256(*source); got != digest {
		return errorf(apicode.ArtifactInput, "%s source SHA-256 is %s, not %s", field, got, digest)
	}
	return nil
}

// preassignedMap holds canonical entries for completion and a parsed map for every derivation.
type preassignedMap struct {
	identities []docs.ImportedIdentity
	targets    map[string]string
	allocated  []string
}

func readPreassignedMap(entries []fixtureImportIdentity) (preassignedMap, error) {
	preassigned := preassignedMap{
		identities: make([]docs.ImportedIdentity, 0, len(entries)),
		targets:    make(map[string]string, len(entries)),
		allocated:  make([]string, 0, len(entries)),
	}
	copies := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !docs.FixtureReferenceKind(entry.Kind) {
			return preassignedMap{}, errorf(apicode.ArtifactInput, "the map names a %q; it maps comments, asks, messages and results", entry.Kind)
		}
		source, err := importedUUID("ids.source", entry.Source)
		if err != nil {
			return preassignedMap{}, err
		}
		copied, err := importedUUID("ids.target", entry.Target)
		if err != nil {
			return preassignedMap{}, err
		}
		key := entry.Kind + "/" + source
		if _, repeated := preassigned.targets[key]; repeated {
			return preassignedMap{}, errorf(apicode.ArtifactInput, "the map names %s %s twice", entry.Kind, source)
		}
		if copies[copied] {
			return preassignedMap{}, errorf(apicode.ArtifactInput, "the map names target %s twice", copied)
		}
		preassigned.targets[key], copies[copied] = copied, true
		preassigned.allocated = append(preassigned.allocated, copied)
		preassigned.identities = append(preassigned.identities, docs.ImportedIdentity{Kind: entry.Kind, Source: source, Target: copied})
	}
	slices.Sort(preassigned.allocated)
	return preassigned, nil
}

// requireFreshFixtureIdentity is called under the owner's lock before queuing any item write.
// Only fixed table/kind pairs are admitted; neither identifier comes from an HTTP input.
func requireFreshFixtureIdentity(ctx context.Context, tx pgx.Tx, table, kind, id string, createdAt time.Time) error {
	switch {
	case table == "comments" && kind == graphstore.KindComment:
	case table == "messages" && kind == graphstore.KindMessage:
	case table == "asks" && kind == graphstore.KindAsk:
	default:
		return fmt.Errorf("unsupported fixture identity table %q and kind %q", table, kind)
	}
	var taken bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from `+table+` where id = $1::uuid)
		or exists(select 1 from graph_nodes where kind = $2 and id = $1::text)`, id, kind).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return errorf(apicode.ArtifactInput, "the %s's mapped id or graph address already exists", strings.TrimSuffix(table, "s"))
	}
	orders, err := graphstore.OrdersAt(ctx, tx, kind, id, createdAt)
	if err != nil {
		return err
	}
	if !orders {
		return errorf(apicode.ArtifactInput, "the store cannot order the %s's source creation time at its mapped address", strings.TrimSuffix(table, "s"))
	}
	return nil
}

type fixtureItemReceipt struct {
	SourceID            string                   `json:"source_id"`
	ID                  string                   `json:"id"`
	Allocated           []string                 `json:"allocated"`
	Created             []string                 `json:"created"`
	AllocatedNotCreated []string                 `json:"allocated_not_created"`
	SourceSHA256        string                   `json:"source_sha256"`
	StoredSHA256        string                   `json:"stored_sha256"`
	Unresolved          []docs.ImportedReference `json:"unresolved"`
	Protected           []docs.ImportedReference `json:"protected"`
}

func itemFixtureReceipt(sourceID, id, digest, body string, allocated []string, unresolved []docs.ImportedReference) fixtureItemReceipt {
	return fixtureItemReceipt{
		SourceID: sourceID, ID: id, Allocated: allocated, Created: []string{id},
		AllocatedNotCreated: allocatedNotCreated(allocated, id), SourceSHA256: digest,
		StoredSHA256: itemblocks.BodySHA256(body), Unresolved: fixtureList(unresolved), Protected: []docs.ImportedReference{},
	}
}

// allocatedNotCreated subtracts the sorted created ids from the allocated ids. Item receipts
// supply one id; the artifact receipt sorts its created ids beside its allocation list.
func allocatedNotCreated(allocated []string, created ...string) []string {
	notCreated := make([]string, 0, len(allocated))
	for _, candidate := range allocated {
		if _, found := slices.BinarySearch(created, candidate); !found {
			notCreated = append(notCreated, candidate)
		}
	}
	return notCreated
}
