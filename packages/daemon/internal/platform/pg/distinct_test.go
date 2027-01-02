package pg

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func keyCollisions(t *testing.T, ctx context.Context, conn *pgx.Conn, keys []Key) []string {
	t.Helper()
	if len(keys) == 0 {
		t.Fatal("UNKNOWN: the key registry is empty")
	}
	fixed, names, ids := map[int64]string{}, map[string]bool{}, map[uint8]bool{}
	namespaces := map[int64]string{1208005: "pull request identity"}
	var texts []string
	var problems []string
	literal := regexp.MustCompile(`'([^']*)'`)
	for _, key := range keys {
		if key.keyData == nil {
			problems = append(problems, "key has no metadata")
			continue
		}
		if key.id == 0 || key.name == "" || key.label == "" ||
			(key.scope != transaction && key.scope != session) ||
			(key.mode != exclusive && key.mode != sharedAndExclusive && key.mode != shared) {
			problems = append(problems, fmt.Sprintf("key %q has incomplete metadata", key.name))
			continue
		}
		if names[key.name] {
			problems = append(problems, "duplicate key name "+key.name)
		}
		names[key.name] = true
		if ids[key.id] {
			problems = append(problems, fmt.Sprintf("duplicate key id %d", key.id))
		}
		ids[key.id] = true
		if key.name == "leader" && key.namespace != strconv.FormatInt(int64(NamespaceLeader), 10) {
			problems = append(problems, "leader namespace differs from NamespaceLeader")
		}
		if key.name == "agentsession.rewind_answer" && key.namespace != strconv.FormatInt(int64(NamespaceRewindAnswer), 10) {
			problems = append(problems, "rewind answer namespace differs from NamespaceRewindAnswer")
		}
		switch key.form {
		case oneFixed:
			prefix := "select pg_advisory_xact_lock("
			if key.scope == session {
				prefix = "select pg_try_advisory_lock("
			}
			if key.sql != prefix+key.namespace+")" {
				problems = append(problems, key.name+" fixed expression differs from its SQL")
				continue
			}
			var value int64
			if err := conn.QueryRow(ctx, "select ("+key.namespace+")::bigint").Scan(&value); err != nil {
				t.Fatal(err)
			}
			if other, exists := fixed[value]; exists {
				problems = append(problems, fmt.Sprintf("%s and %s share %d", other, key.name, value))
			}
			fixed[value] = key.name
			if match := literal.FindStringSubmatch(key.namespace); len(match) == 2 {
				texts = append(texts, match[1])
			}
		case oneText:
			match := literal.FindStringSubmatch(key.sql)
			if len(match) != 2 || match[1] == "" || match[1] != key.namespace {
				problems = append(problems, key.name+" prefix differs from its SQL")
				continue
			}
			texts = append(texts, key.namespace)
		case twoKey:
			prefix := "select pg_advisory_xact_lock("
			if key.mode == shared {
				prefix = "select pg_advisory_xact_lock_shared("
			}
			if !strings.HasPrefix(key.sql, prefix+key.namespace+",") {
				problems = append(problems, key.name+" namespace or lock mode differs from its SQL")
				continue
			}
			var namespace int64
			if err := conn.QueryRow(ctx, "select ("+key.namespace+")::bigint").Scan(&namespace); err != nil {
				t.Fatal(err)
			}
			if other, exists := namespaces[namespace]; exists {
				problems = append(problems, fmt.Sprintf("%s and %s share namespace %d", other, key.name, namespace))
			}
			namespaces[namespace] = key.name
		default:
			problems = append(problems, fmt.Sprintf("key %q has unknown form", key.name))
		}
	}
	for i, a := range texts {
		for _, b := range texts[i+1:] {
			if strings.HasPrefix(a, b) || strings.HasPrefix(b, a) {
				problems = append(problems, fmt.Sprintf("key texts %q and %q overlap", a, b))
			}
		}
	}
	return problems
}

func TestEveryAdvisoryLockKeyIsDistinct(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testdb.PlainDatabase(t, "legion_lock_distinct"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	keys := Keys()
	planted := Key{&keyData{id: 255, name: "planted", label: "planted", form: twoKey, namespace: "1208002", scope: transaction, mode: exclusive, sql: `select pg_advisory_xact_lock(1208002, hashtext($1::text))`}}
	problems := keyCollisions(t, ctx, conn, append(keys, planted))
	if len(problems) != 1 || !strings.Contains(problems[0], "leader and planted share namespace 1208002") {
		t.Fatalf("duplicate namespace control: %v", problems)
	}
	tree := *KeyTree.keyData
	tree.namespace = KeyAgentSessionRewindAnswer.namespace
	tree.sql = strings.Replace(tree.sql, KeyTree.namespace, tree.namespace, 1)
	colliding := Keys()
	colliding[slices.Index(colliding, KeyTree)] = Key{&tree}
	if problems := keyCollisions(t, ctx, conn, colliding); len(problems) != 1 ||
		!strings.Contains(problems[0], "tree and agentsession.rewind_answer share namespace "+tree.namespace) {
		t.Fatalf("tree and rewind namespace control: %v", problems)
	}
	rewindID := *KeyAgentSessionRewindAnswer.keyData
	rewindID.id = KeyBarrier.id
	colliding = Keys()
	colliding[slices.Index(colliding, KeyAgentSessionRewindAnswer)] = Key{&rewindID}
	if problems := keyCollisions(t, ctx, conn, colliding); len(problems) != 1 ||
		problems[0] != fmt.Sprintf("duplicate key id %d", KeyBarrier.id) {
		t.Fatalf("barrier and rewind registry ID control: %v", problems)
	}
	rewind := *KeyAgentSessionRewindAnswer.keyData
	rewind.sql = strings.Replace(rewind.sql, "pg_advisory_xact_lock_shared(", "pg_advisory_xact_lock(", 1)
	wrongMode := Keys()
	wrongMode[slices.Index(wrongMode, KeyAgentSessionRewindAnswer)] = Key{&rewind}
	if problems := keyCollisions(t, ctx, conn, wrongMode); len(problems) != 1 ||
		!strings.Contains(problems[0], "agentsession.rewind_answer namespace or lock mode differs from its SQL") {
		t.Fatalf("rewind lock mode control accepted an exclusive statement: %v", problems)
	}
	for _, mutate := range []func(*keyData){
		func(k *keyData) { k.id = 0 },
		func(k *keyData) { k.scope = keyScope(255) },
		func(k *keyData) { k.mode = keyMode(255) },
	} {
		invalid := Keys()
		data := *invalid[0].keyData
		mutate(&data)
		invalid[0] = Key{&data}
		if problems := keyCollisions(t, ctx, conn, invalid); len(problems) == 0 {
			t.Fatal("invalid key metadata was accepted")
		}
	}
	if problems := keyCollisions(t, ctx, conn, keys); len(problems) != 0 {
		t.Fatalf("registry collisions: %s", strings.Join(problems, "; "))
	}
}
