package store

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const DatabaseRightsMigration = "20261208034000_database_rights.up.sql"

//go:embed roles_policy.json
var databaseRightsSource []byte

//go:embed roles_migration.sql
var databaseRightsTemplate string

type DatabaseObjectRights struct {
	Name          string         `json:"name"`
	Kind          string         `json:"kind"`
	Arguments     string         `json:"arguments,omitempty"`
	Identity      string         `json:"identity"`
	Owner         string         `json:"owner"`
	Public        []string       `json:"public"`
	Serving       []string       `json:"serving"`
	Compatibility []string       `json:"compatibility"`
	Migration     []string       `json:"migration"`
	Source        string         `json:"source"`
	Routine       *routineRights `json:"routine,omitempty"`
	Created       int            `json:"created,omitempty"`
	Dropped       int            `json:"dropped,omitempty"`
}

func (o DatabaseObjectRights) SQLKind() string {
	switch o.Kind {
	case "function", "aggregate":
		return "function"
	case "procedure", "sequence", "type":
		return o.Kind
	default:
		return "table"
	}
}

// Qualified permits only the validated schema binding. PostgreSQL supplies the
// signature spelling. Neither identifiers nor rights come from a database URL.
func (o DatabaseObjectRights) Qualified(schema string) string {
	name := pgx.Identifier{schema, o.Name}.Sanitize()
	if o.Kind == "function" || o.Kind == "procedure" || o.Kind == "aggregate" {
		name += "(" + o.Arguments + ")"
	}
	return name
}

type routineRights struct {
	Returns         string   `json:"returns"`
	SetReturning    bool     `json:"set_returning"`
	Language        string   `json:"language"`
	Volatility      string   `json:"volatility"`
	SecurityDefiner bool     `json:"security_definer"`
	Strict          bool     `json:"strict"`
	Leakproof       bool     `json:"leakproof"`
	Parallel        string   `json:"parallel"`
	Settings        []string `json:"settings"`
	BodySHA256      string   `json:"body_sha256"`
}

type namedExtensionObject struct {
	Extension  string   `json:"extension"`
	Kind       string   `json:"kind"`
	Identities []string `json:"identities"`
}

type RightsPolicy struct {
	Format           string              `json:"format"`
	SourceSchema     string              `json:"source_schema"`
	MigrationRole    string              `json:"migration_role"`
	ServingRole      string              `json:"serving_role"`
	Database         databaseScopeRights `json:"database"`
	Schema           databaseScopeRights `json:"schema"`
	Defaults         json.RawMessage     `json:"defaults"`
	MetadataJSON     json.RawMessage     `json:"deployment_metadata"`
	metadata         []deploymentMetadata
	Objects          []DatabaseObjectRights `json:"objects"`
	TransientObjects []DatabaseObjectRights `json:"transient_objects"`
	NamedExclusions  []namedExtensionObject `json:"named_exclusions"`
	PartitionedAudit partitionedAuditRights `json:"partitioned_audit"`
}

type databaseScopeRights struct {
	Migration []string `json:"migration"`
	Serving   []string `json:"serving"`
}

// DatabaseRightsPolicy reads the sole rights registry. Transient roots have
// explicit creation and removal versions, not a maximum-version approximation.
func DatabaseRightsPolicy() (RightsPolicy, error) {
	var policy RightsPolicy
	if err := json.Unmarshal(databaseRightsSource, &policy); err != nil {
		return policy, err
	}
	if err := json.Unmarshal(policy.MetadataJSON, &policy.metadata); err != nil {
		return policy, err
	}
	for i := range policy.metadata {
		acl, err := json.Marshal(policy.metadata[i].SchemaACL)
		if err != nil {
			return policy, err
		}
		policy.metadata[i].schemaACL = acl
	}
	for _, objects := range [][]DatabaseObjectRights{policy.Objects, policy.TransientObjects, policy.PartitionedAudit.Objects} {
		for i := range objects {
			o := &objects[i]
			o.Owner = policy.MigrationRole
			o.Public = []string{}
			o.Compatibility = slices.Clone(o.Serving)
			o.Migration = []string{"OWNER"}
			o.Identity = policy.SourceSchema + "." + o.Name
			if o.Kind == "function" || o.Kind == "procedure" || o.Kind == "aggregate" {
				o.Identity += "(" + o.Arguments + ")"
			}
		}
	}
	return policy, nil
}

// DatabaseRightsJSON reads embedded files only. It opens no credential source or
// network connection and does not load serving configuration.
func DatabaseRightsJSON() ([]byte, error) {
	digest, err := MigrationsDigest()
	if err != nil {
		return nil, err
	}
	var document map[string]any
	if err := json.Unmarshal(databaseRightsSource, &document); err != nil {
		return nil, err
	}
	for _, objects := range [][]any{document["objects"].([]any), document["transient_objects"].([]any), document["partitioned_audit"].(map[string]any)["objects"].([]any)} {
		for _, value := range objects {
			object := value.(map[string]any)
			object["owner"] = document["migration_role"]
			object["public"] = []string{}
			object["compatibility"] = object["serving"]
			object["migration"] = []string{"OWNER"}
			identity := document["source_schema"].(string) + "." + object["name"].(string)
			kind := object["kind"].(string)
			if kind == "function" || kind == "procedure" || kind == "aggregate" {
				identity += "(" + object["arguments"].(string) + ")"
			}
			object["identity"] = identity
			if object["arguments"] == "" {
				delete(object, "arguments")
			}
		}
	}
	document["migration_set_digest"] = digest
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(document); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// RenderDatabaseRightsMigration emits today's scoped policy. Historical snapshots
// retain their own roots. Cumulative catalog effects, not text equality, bind them.
func RenderDatabaseRightsMigration() ([]byte, error) {
	return RenderDatabaseRightsMigrationFor()
}

// RenderDatabaseRightsMigrationFor emits only the named current-policy roots.
// With no names it emits all current roots. This offline producer is also used by
// later creating migrations and labelled integration candidates.
func RenderDatabaseRightsMigrationFor(names ...string) ([]byte, error) {
	var source map[string]any
	if err := json.Unmarshal(databaseRightsSource, &source); err != nil {
		return nil, err
	}
	if len(names) != 0 {
		selected := make([]any, 0, len(names))
		for _, value := range source["objects"].([]any) {
			if slices.Contains(names, value.(map[string]any)["name"].(string)) {
				selected = append(selected, value)
			}
		}
		if len(selected) != len(names) {
			return nil, fmt.Errorf("cipher rights: scoped emission requires distinct known object names")
		}
		source["objects"] = selected
	}
	// Neither transient roots nor later policy entries belong to a historical
	// grant snapshot. The locked current-policy guard owns the complete census.
	delete(source, "transient_objects")
	delete(source, "named_exclusions")
	var compact bytes.Buffer
	encoder := json.NewEncoder(&compact)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(source); err != nil {
		return nil, err
	}
	text := strings.Replace(databaseRightsTemplate, "__CIPHER_RIGHTS_POLICY__", strings.TrimSuffix(compact.String(), "\n"), 1)
	text = strings.ReplaceAll(text, "__CIPHER_RIGHTS_CATALOG__", strings.ReplaceAll(databaseRightsCatalog, "$1", "schema_name"))
	return []byte(text), nil
}

type rightsQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type catalogRight struct {
	Kind            string           `json:"kind"`
	Name            string           `json:"name"`
	Arguments       string           `json:"arguments"`
	Identity        string           `json:"identity"`
	Owner           string           `json:"owner"`
	Parent          string           `json:"parent"`
	Extension       string           `json:"extension"`
	ExtensionSafe   bool             `json:"extension_safe"`
	SecurityDefiner bool             `json:"security_definer"`
	Routine         *routineRights   `json:"routine"`
	ACL             []catalogACL     `json:"acl"`
	RawACL          []catalogACL     `json:"raw_acl"`
	Relation        *catalogRelation `json:"relation"`
}

type catalogACL struct {
	Role        string `json:"role"`
	Privilege   string `json:"privilege"`
	GrantOption bool   `json:"grant_option"`
}

type rightsGuard struct{ policy RightsPolicy }

func objectRightsKey(kind, name, arguments string) string {
	return kind + ":" + name + "(" + arguments + ")"
}

func collectDatabaseRights(ctx context.Context, db rightsQuerier, schema string) ([]catalogRight, error) {
	rows, err := db.Query(ctx, databaseRightsCatalog, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var catalog []catalogRight
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var object catalogRight
		if err := json.Unmarshal(data, &object); err != nil {
			return nil, err
		}
		catalog = append(catalog, object)
	}
	return catalog, rows.Err()
}

// safe runs after lockAndPin and before every write. It uses the runner's own
// transaction, never a second pool connection. A nil guard is test-only history.
func (g *rightsGuard) safe(ctx context.Context, tx pgx.Tx) error {
	if g == nil {
		return nil
	}
	var schema, role string
	if err := tx.QueryRow(ctx, `select coalesce(current_schema(),''),current_user::text`).Scan(&schema, &role); err != nil {
		return migrationBootstrapError("cannot inspect the locked migration identity")
	}
	if role != g.policy.MigrationRole {
		return migrationBootstrapError("current role must be %s", g.policy.MigrationRole)
	}
	if err := checkRightsBoundary(ctx, tx, schema, g.policy, false); err != nil {
		return err
	}
	return g.check(ctx, tx, schema, false)
}

func (g *rightsGuard) terminal(ctx context.Context, tx pgx.Tx) error {
	if g == nil {
		return nil
	}
	var schema string
	if err := tx.QueryRow(ctx, `select coalesce(current_schema(),'')`).Scan(&schema); err != nil {
		return err
	}
	return g.check(ctx, tx, schema, true)
}

// The final index may survive refusal, but its unvalidated record must not commit.
func (g *rightsGuard) finishIfComplete(ctx context.Context, tx pgx.Tx, migrations []pgmigrate.Migration) error {
	if g == nil {
		return nil
	}
	recorded, err := pgmigrate.ReadRecorded(ctx, tx, versionTable)
	if err != nil {
		return err
	}
	applied := make(map[int]bool, len(recorded))
	for _, row := range recorded {
		applied[row.Version] = true
	}
	for _, migration := range migrations {
		if !applied[migration.Version] {
			return nil
		}
	}
	return g.terminal(ctx, tx)
}

// CheckDatabaseRights uses the production collector and current-policy checker.
// The final check requires every current root and exact raw/effective boundaries.
func CheckDatabaseRights(ctx context.Context, db rightsQuerier, schema string) error {
	policy, err := DatabaseRightsPolicy()
	if err != nil {
		return err
	}
	return (&rightsGuard{policy}).check(ctx, db, schema, true)
}

func (g *rightsGuard) check(ctx context.Context, db rightsQuerier, schema string, final bool) error {
	if schema != "public" && schema != "broker_test" {
		return fmt.Errorf("cipher rights: unsupported schema binding %q", schema)
	}
	catalog, err := collectDatabaseRights(ctx, db, schema)
	if err != nil {
		return err
	}
	metadata, err := g.metadata(ctx, db, schema, catalog)
	if err != nil {
		return err
	}
	expected := make(map[string]DatabaseObjectRights, len(g.policy.Objects)+len(g.policy.TransientObjects))
	for _, object := range g.policy.Objects {
		expected[objectRightsKey(object.Kind, object.Name, object.Arguments)] = object
	}
	activeTransient := make(map[string]bool)
	if !final && len(g.policy.TransientObjects) != 0 {
		recorded, err := pgmigrate.ReadRecorded(ctx, db, versionTable)
		if err != nil {
			return err
		}
		versions := make(map[int]bool, len(recorded))
		for _, row := range recorded {
			versions[row.Version] = true
		}
		for _, object := range g.policy.TransientObjects {
			if versions[object.Created] && !versions[object.Dropped] {
				expected[objectRightsKey(object.Kind, object.Name, object.Arguments)] = object
				activeTransient[objectRightsKey(object.Kind, object.Name, object.Arguments)] = true
			}
		}
	}
	strict, err := g.auditForm(schema, catalog, expected)
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(catalog))
	classified := make([]bool, len(catalog))
	classifiedNames := make(map[string]bool, len(catalog))
	// Roots first. Dependents must resolve to a classified root, recursively.
	for i, object := range catalog {
		if object.Parent != "" {
			continue
		}
		key := objectRightsKey(object.Kind, object.Name, object.Arguments)
		if object.Extension != "" {
			if !g.namedExtension(object) {
				return fmt.Errorf("cipher rights: unknown extension member %s (%s)", object.Identity, object.Extension)
			}
			classified[i], classifiedNames[object.Name] = true, true
			continue
		}
		want, ok := expected[key]
		if deployment, ok := metadata[key]; ok {
			want = deployment
		}
		_, deployment := metadata[key]
		if !ok && !deployment {
			if object.Kind != "cast" && object.Owner != g.policy.MigrationRole {
				return migrationBootstrapError("%s owner must be %s (found %s)", object.Identity, g.policy.MigrationRole, object.Owner)
			}
			return fmt.Errorf("cipher rights: unknown application %s %s", object.Kind, object.Identity)
		}
		if err := g.safeObject(schema, object, want); err != nil {
			return err
		}
		if !deployment && (final || strict[object.Name]) {
			if err := checkObjectACL(schema, object, g.policy.MigrationRole, g.policy.ServingRole, want.Serving); err != nil {
				return err
			}
		}
		seen[key], classified[i], classifiedNames[object.Name] = true, true, true
	}
	for remaining := len(catalog); remaining > 0; remaining-- {
		changed := false
		for i, object := range catalog {
			if object.Parent == "" || classified[i] || !classifiedNames[object.Parent] {
				continue
			}
			key := objectRightsKey(object.Kind, object.Name, object.Arguments)
			want, partition := expected[key]
			partition = partition && strict[object.Name] && object.Relation != nil && object.Relation.IsPartition
			if !partition && object.Kind != "index" && object.Kind != "row_type" && object.Kind != "array_type" && object.Kind != "toast" {
				return fmt.Errorf("cipher rights: unknown dependent kind %s", object.Kind)
			}
			if object.Extension != "" && !g.namedExtension(object) {
				return fmt.Errorf("cipher rights: unknown extension member %s (%s)", object.Identity, object.Extension)
			}
			// Extension array types derive identity and ACLs from their named element.
			if object.Extension == "" && !extensionParent(catalog, object.Parent) {
				if err := g.safeObject(schema, object, want); err != nil {
					return err
				}
				if final || strict[object.Parent] {
					if err := checkObjectACL(schema, object, g.policy.MigrationRole, g.policy.ServingRole, want.Serving); err != nil {
						return err
					}
					if strict[object.Parent] {
						strict[object.Name] = true
					}
				}
			}
			if partition {
				seen[key] = true
			}
			classified[i], classifiedNames[object.Name], changed = true, true, true
		}
		if !changed {
			break
		}
	}
	for i, object := range catalog {
		if !classified[i] {
			return fmt.Errorf("cipher rights: orphan dependent %s", object.Identity)
		}
	}
	for key := range activeTransient {
		if !seen[key] {
			return fmt.Errorf("cipher rights: missing transient application object %s", key)
		}
	}
	if !final {
		return nil
	}
	for key := range expected {
		if !seen[key] {
			return fmt.Errorf("cipher rights: missing application object %s", key)
		}
	}
	return checkRightsBoundary(ctx, db, schema, g.policy, true)
}

func extensionParent(catalog []catalogRight, parent string) bool {
	return parent != "" && slices.ContainsFunc(catalog, func(o catalogRight) bool { return o.Name == parent && o.Extension != "" })
}

func (g *rightsGuard) namedExtension(object catalogRight) bool {
	identity := strings.ReplaceAll(object.Identity, "broker_test.", "public.")
	kind := object.Kind
	if kind == "array_type" {
		kind = "type"
	}
	return object.ExtensionSafe && !object.SecurityDefiner && slices.ContainsFunc(g.policy.NamedExclusions, func(e namedExtensionObject) bool {
		return e.Extension == object.Extension && e.Kind == kind && slices.Contains(e.Identities, identity)
	})
}

func (g *rightsGuard) safeObject(schema string, object catalogRight, want DatabaseObjectRights) error {
	if object.Owner != g.policy.MigrationRole {
		return migrationBootstrapError("%s owner must be %s (found %s)", object.Identity, g.policy.MigrationRole, object.Owner)
	}
	if want.Routine == nil {
		if object.SecurityDefiner {
			return fmt.Errorf("cipher rights: SECURITY DEFINER %s is not allowlisted", object.Identity)
		}
		return nil
	}
	actual := object.Routine
	pinned := *want.Routine
	pinned.Settings = make([]string, len(want.Routine.Settings))
	for i, setting := range want.Routine.Settings {
		pinned.Settings[i] = strings.ReplaceAll(setting, "__SCHEMA__", schema)
	}
	if actual == nil || actual.Returns != pinned.Returns || actual.SetReturning != pinned.SetReturning ||
		actual.Language != pinned.Language || actual.Volatility != pinned.Volatility || actual.SecurityDefiner != pinned.SecurityDefiner ||
		actual.Strict != pinned.Strict || actual.Leakproof != pinned.Leakproof || actual.Parallel != pinned.Parallel ||
		actual.BodySHA256 != pinned.BodySHA256 || !slices.Equal(actual.Settings, pinned.Settings) {
		return fmt.Errorf("cipher rights: unsafe helper definition %s", object.Identity)
	}
	return nil
}

func checkObjectACL(schema string, object catalogRight, owner, serving string, want []string) error {
	if object.Kind == "array_type" && len(object.RawACL) != 0 {
		return fmt.Errorf("cipher rights: array type %s.%s has an independent ACL", schema, object.Name)
	}
	var actual []string
	for _, acl := range object.ACL {
		if acl.Role == owner {
			continue
		}
		if acl.Role != serving || acl.GrantOption {
			return fmt.Errorf("cipher rights: %s unexpected ACL %+v", object.Identity, acl)
		}
		actual = append(actual, acl.Privilege)
	}
	slices.Sort(actual)
	want = slices.Clone(want)
	slices.Sort(want)
	if !slices.Equal(actual, want) {
		return fmt.Errorf("cipher rights: %s serving ACL %v, want %v", object.Identity, actual, want)
	}
	return nil
}

func checkRightsBoundary(ctx context.Context, db rightsQuerier, schema string, policy RightsPolicy, final bool) error {
	if schema != "public" && schema != "broker_test" {
		return migrationBootstrapError("unbound Cipher schema; expected public or broker_test")
	}
	var problem string
	if err := db.QueryRow(ctx, migrationBootstrapBoundary, schema, policy.MigrationRole, policy.ServingRole,
		policy.Schema.Migration, policy.Schema.Serving, policy.Database.Migration, policy.Database.Serving, policy.MetadataJSON).Scan(&problem); err != nil {
		return migrationBootstrapError("cannot inspect database/schema %s ACL boundary", schema)
	}
	if problem != "" {
		return migrationBootstrapError("%s", problem)
	}
	if err := db.QueryRow(ctx, databaseRightsBoundary, schema, final, policy.Defaults, policy.MigrationRole, policy.ServingRole).Scan(&problem); err != nil {
		return err
	}
	if problem != "" {
		return fmt.Errorf("cipher rights: %s", problem)
	}
	return nil
}

// WriteDatabaseRights keeps the CLI's only output operation small and testable.
func WriteDatabaseRights(w io.Writer) error {
	data, err := DatabaseRightsJSON()
	if err != nil {
		return err
	}
	n, err := w.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}
