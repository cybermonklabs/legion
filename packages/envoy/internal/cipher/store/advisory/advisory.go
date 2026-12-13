// Package advisory owns Cipher's advisory lock classes and their deployed key encodings.
package advisory

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Kind is the representation from which PostgreSQL obtains a class's bigint key.
type Kind string

const (
	Bigint Kind = "bigint"
	Text   Kind = "text"
	JSON   Kind = "json"
)

// Class describes a lock namespace. Classes returns copies; changing one cannot
// change the registry or the keys a constructor produces.
type Class struct {
	Name       string
	Kind       Kind
	Expression string
	Prefix     string
}

type lockClass struct {
	Class
	xact, tryXact, hold, tryHold, unlock string
}

func class(name string, kind Kind, expression, prefix string) lockClass {
	return lockClass{
		Class:   Class{Name: name, Kind: kind, Expression: expression, Prefix: prefix},
		xact:    "select pg_advisory_xact_lock(" + expression + ")",
		tryXact: "select pg_try_advisory_xact_lock(" + expression + ")",
		hold:    "select pg_advisory_lock(" + expression + ")",
		tryHold: "select pg_try_advisory_lock(" + expression + ")",
		unlock:  "select pg_advisory_unlock(" + expression + ")",
	}
}

const (
	migrateClass = iota
	servingClass
	launcherKeyClass
	pendingNamesClass
	sessionClass
	personSubjectClass
	projectStandingClass
	storetestTemplateClass
	migrationRunnerClass
	onePasswordBudgetClass
	auditMarkClass
	mixedMigrationClass
)

// This is the only class list. The JSON expressions deliberately hash the bound
// compact JSON bytes used by the previous release, not json_build_array's spaced
// SQL rendering. The template class deliberately keeps hashtext, not hashtextextended.
var classes = [...]lockClass{
	migrateClass:           class("migrate", Bigint, "8330001", ""),
	servingClass:           class("serving", Bigint, "8330019", ""),
	launcherKeyClass:       class("launcher-key", Text, "hashtextextended('launcher-key ' || $1, 0)", "launcher-key "),
	pendingNamesClass:      class("pending-names", JSON, "hashtextextended($1, 0)", "[\"<enrollment UUID>\","),
	sessionClass:           class("session", JSON, "hashtextextended($1, 0)", "[\"session\","),
	personSubjectClass:     class("person-subject", Text, "hashtextextended('person-subject:' || $1, 0)", "person-subject:"),
	projectStandingClass:   class("project-standing", Text, "hashtextextended('project-standing:missing', 0)", "project-standing:"),
	storetestTemplateClass: class("storetest-template", Text, "hashtext('envoy broker storetest template')", "envoy broker storetest template"),
	migrationRunnerClass:   class("migration-runner", Text, "hashtextextended('cipher-migration-runner:', 0)", "cipher-migration-runner:"),
	// onepassword-budget serializes each replica's read-and-add of the 1Password
	// request count in onepassword_requests. 8330042 is the key the previous
	// release's budget takes, so replicas of both releases count one at a time. It
	// is neither store.Migrate's 8330001 nor enroll's serving lock 8330019.
	onePasswordBudgetClass: class("onepassword-budget", Bigint, "8330042", ""),
	auditMarkClass:         class("audit-mark", Text, "hashtextextended('cipher-audit-mark:', 0)", "cipher-audit-mark:"),
	// An earlier release's boot holds this session key while it builds and records the numbered
	// concurrent indexes, so the explicit runner holds the same key around those indexes alone.
	mixedMigrationClass: class("mixed-migration", Bigint, "8330002", ""),
}

// Reserved for the observation consumers, which must join this registry rather
// than introducing another key format when they are implemented.
var reservedPrefixes = [...]string{"cipher-sample:", "cipher-observation:"}

// Classes returns the canonical class descriptions without exposing the list.
func Classes() []Class {
	out := make([]Class, len(classes))
	for i := range classes {
		out[i] = classes[i].Class
	}
	return out
}

// Key can be obtained only from a named constructor. Its zero value is invalid.
type Key struct {
	class *lockClass
	args  []any
}

func Migrate() Key { return Key{class: &classes[migrateClass]} }
func Serving() Key { return Key{class: &classes[servingClass]} }
func LauncherKey(thumbprint string) Key {
	return Key{class: &classes[launcherKeyClass], args: []any{thumbprint}}
}
func PendingNames(enrollmentID, name string) Key {
	// A slice of strings always marshals. Retain encoding/json's escaping exactly
	// as lockPendingNames in the deployed release, including HTML and U+2028.
	data, _ := json.Marshal([]string{enrollmentID, name})
	return Key{class: &classes[pendingNamesClass], args: []any{string(data)}}
}
func Session(name, carry string) Key {
	data, _ := json.Marshal([]string{"session", name, carry})
	return Key{class: &classes[sessionClass], args: []any{string(data)}}
}
func PersonSubject(person string) Key {
	return Key{class: &classes[personSubjectClass], args: []any{person}}
}
func ProjectStandingMissing() Key { return Key{class: &classes[projectStandingClass]} }
func StoretestTemplate() Key      { return Key{class: &classes[storetestTemplateClass]} }
func MigrationRunner() Key        { return Key{class: &classes[migrationRunnerClass]} }
func OnePasswordBudget() Key      { return Key{class: &classes[onePasswordBudgetClass]} }
func MixedMigration() Key         { return Key{class: &classes[mixedMigrationClass]} }

// AuditMark elects one marker transaction until that transaction ends.
func AuditMark() Key { return Key{class: &classes[auditMarkClass]} }

// Querier is the pgx.Tx subset used by the transaction lock operations.
type Querier interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (k Key) valid() error {
	if k.class == nil {
		return fmt.Errorf("advisory: use a named key constructor")
	}
	return nil
}

// Xact holds k until q's transaction ends.
func Xact(ctx context.Context, q Querier, k Key) error {
	if err := k.valid(); err != nil {
		return err
	}
	_, err := q.Exec(ctx, k.class.xact, k.args...)
	return err
}

// TryXact takes k until q's transaction ends, or returns false without waiting.
func TryXact(ctx context.Context, q Querier, k Key) (bool, error) {
	if err := k.valid(); err != nil {
		return false, err
	}
	var acquired bool
	err := q.QueryRow(ctx, k.class.tryXact, k.args...).Scan(&acquired)
	return acquired, err
}

// Hold blocks until conn owns k or ctx ends. The caller owns conn and must discard
// it on an ambiguous acquisition or release error, not return it for reuse.
func Hold(ctx context.Context, conn *pgx.Conn, k Key) (release func(context.Context) error, err error) {
	if err := k.valid(); err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, k.class.hold, k.args...); err != nil {
		return nil, err
	}
	return releaser(conn, k), nil
}

// TryHold executes one nonblocking session-lock attempt outside a transaction.
// Contention returns nil, false, nil, with no statement or snapshot left open.
// The owner must discard conn on any acquisition/release error whose lock state
// is unknown. Retry timing belongs to that owner, never to this helper.
func TryHold(ctx context.Context, conn *pgx.Conn, k Key) (release func(context.Context) error, acquired bool, err error) {
	if err := k.valid(); err != nil {
		return nil, false, err
	}
	if conn.PgConn().TxStatus() != 'I' {
		return nil, false, fmt.Errorf("advisory: TryHold requires a connection outside a transaction")
	}
	if err := conn.QueryRow(ctx, k.class.tryHold, k.args...).Scan(&acquired); err != nil {
		return nil, false, err
	}
	if !acquired {
		return nil, false, nil
	}
	return releaser(conn, k), true, nil
}

func releaser(conn *pgx.Conn, k Key) func(context.Context) error {
	return func(ctx context.Context) error {
		var held bool
		if err := conn.QueryRow(ctx, k.class.unlock, k.args...).Scan(&held); err != nil {
			return err
		}
		if !held {
			return fmt.Errorf("advisory: session does not hold %s", k.class.Name)
		}
		return nil
	}
}
