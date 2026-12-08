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
)

const DatabaseRightsMigration = "20261208034000_database_rights.up.sql"

//go:embed roles_policy.json
var databaseRightsSource []byte

//go:embed roles_migration.sql
var databaseRightsTemplate string

type DatabaseObjectRights struct {
	Name          string   `json:"name"`
	Kind          string   `json:"kind"`
	Arguments     string   `json:"arguments,omitempty"`
	Identity      string   `json:"identity"`
	Owner         string   `json:"owner"`
	Public        []string `json:"public"`
	Serving       []string `json:"serving"`
	Compatibility []string `json:"compatibility"`
	Migration     []string `json:"migration"`
	Source        string   `json:"source"`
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

// Qualified permits the one schema binding; names, kinds, signatures and rights
// never come from a database URL. PostgreSQL supplies catalog signature spelling.
func (o DatabaseObjectRights) Qualified(schema string) string {
	name := pgx.Identifier{schema, o.Name}.Sanitize()
	if o.Kind == "function" || o.Kind == "procedure" || o.Kind == "aggregate" {
		name += "(" + o.Arguments + ")"
	}
	return name
}

type RightsPolicy struct {
	Format        string                 `json:"format"`
	SourceSchema  string                 `json:"source_schema"`
	MigrationRole string                 `json:"migration_role"`
	ServingRole   string                 `json:"serving_role"`
	Database      databaseScopeRights    `json:"database"`
	Schema        databaseScopeRights    `json:"schema"`
	Objects       []DatabaseObjectRights `json:"objects"`
}

type databaseScopeRights struct {
	Migration []string `json:"migration"`
	Serving   []string `json:"serving"`
}

// DatabaseRightsPolicy is the typed application-object and administrator
// boundary part of the offline contract, read from the sole rights registry.
func DatabaseRightsPolicy() (RightsPolicy, error) {
	var policy RightsPolicy
	if err := json.Unmarshal(databaseRightsSource, &policy); err != nil {
		return policy, err
	}
	for i := range policy.Objects {
		o := &policy.Objects[i]
		o.Owner = policy.MigrationRole
		o.Public = []string{}
		o.Compatibility = slices.Clone(o.Serving)
		o.Migration = []string{"OWNER"}
		o.Identity = policy.SourceSchema + "." + o.Name
		if o.Kind == "function" || o.Kind == "procedure" || o.Kind == "aggregate" {
			o.Identity += "(" + o.Arguments + ")"
		}
	}
	return policy, nil
}

// DatabaseRightsJSON reads only embedded files. In particular it loads no broker
// settings and opens neither a credential source nor a network connection.
func DatabaseRightsJSON() ([]byte, error) {
	digest, err := MigrationsDigest()
	if err != nil {
		return nil, err
	}
	var document map[string]any
	if err := json.Unmarshal(databaseRightsSource, &document); err != nil {
		return nil, err
	}
	for _, value := range document["objects"].([]any) {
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
	document["migration_set_digest"] = digest
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(document); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// RenderDatabaseRightsMigration renders the immutable timestamp migration from
// the same embedded source as the command, without a self-referential digest.
// Schema binding happens once, to current_schema(), after its validation in SQL.
func RenderDatabaseRightsMigration() ([]byte, error) {
	var source any
	if err := json.Unmarshal(databaseRightsSource, &source); err != nil {
		return nil, err
	}
	var compact bytes.Buffer
	encoder := json.NewEncoder(&compact)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(source); err != nil {
		return nil, err
	}
	return []byte(strings.Replace(databaseRightsTemplate, "__CIPHER_RIGHTS_POLICY__", strings.TrimSuffix(compact.String(), "\n"), 1)), nil
}

type rightsQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type catalogRight struct {
	Kind            string       `json:"kind"`
	Name            string       `json:"name"`
	Arguments       string       `json:"arguments"`
	Owner           string       `json:"owner"`
	Parent          string       `json:"parent"`
	Extension       string       `json:"extension"`
	SecurityDefiner bool         `json:"security_definer"`
	ACL             []catalogACL `json:"acl"`
	RawACL          []catalogACL `json:"raw_acl"`
}

type catalogACL struct {
	Role        string `json:"role"`
	Privilege   string `json:"privilege"`
	GrantOption bool   `json:"grant_option"`
}

// CheckDatabaseRights inventories every pg_class, pg_proc and pg_type object in
// the bound namespace before comparing rights. Indexes and automatic row/array
// types are admitted only through catalog parent/dependency relationships.
// Extension membership never exempts an object without a named policy exclusion.
func CheckDatabaseRights(ctx context.Context, db rightsQuerier, schema string) error {
	if schema != "public" && schema != "broker_test" {
		return fmt.Errorf("cipher rights: unsupported schema binding %q", schema)
	}
	policy, err := DatabaseRightsPolicy()
	if err != nil {
		return err
	}
	rows, err := db.Query(ctx, databaseRightsCatalog, schema)
	if err != nil {
		return err
	}
	var catalog []catalogRight
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			rows.Close()
			return err
		}
		var object catalogRight
		if err := json.Unmarshal(data, &object); err != nil {
			rows.Close()
			return err
		}
		catalog = append(catalog, object)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	expected := make(map[string]DatabaseObjectRights, len(policy.Objects))
	for _, object := range policy.Objects {
		expected[object.Kind+":"+object.Name+"("+object.Arguments+")"] = object
	}
	seen := make(map[string]bool, len(catalog))
	// Set completeness first; no ACL-only subset can pass this assertion.
	for _, object := range catalog {
		key := object.Kind + ":" + object.Name + "(" + object.Arguments + ")"
		if object.Extension != "" {
			return fmt.Errorf("cipher rights: unknown extension member %s.%s (%s)", schema, object.Name, object.Extension)
		}
		if object.Parent != "" {
			if object.Kind != "index" && object.Kind != "row_type" && object.Kind != "array_type" && object.Kind != "toast" {
				return fmt.Errorf("cipher rights: unknown dependent kind %s", object.Kind)
			}
			if !slices.ContainsFunc(catalog, func(parent catalogRight) bool {
				return parent.Name == object.Parent && parent.Extension == "" && parent.Kind != "index" && parent.Kind != "array_type"
			}) {
				return fmt.Errorf("cipher rights: orphan dependent %s.%s", schema, object.Name)
			}
		} else {
			if _, ok := expected[key]; !ok {
				return fmt.Errorf("cipher rights: unknown application %s %s.%s(%s)", object.Kind, schema, object.Name, object.Arguments)
			}
			seen[key] = true
		}
	}
	for key := range expected {
		if !seen[key] {
			return fmt.Errorf("cipher rights: missing application object %s", key)
		}
	}
	for _, object := range catalog {
		if object.Owner != "cipher_migrate" {
			return fmt.Errorf("cipher rights: %s.%s owner is %s, want cipher_migrate", schema, object.Name, object.Owner)
		}
		if object.SecurityDefiner {
			return fmt.Errorf("cipher rights: SECURITY DEFINER %s.%s is not allowlisted", schema, object.Name)
		}
		if object.Kind == "array_type" && len(object.RawACL) != 0 {
			return fmt.Errorf("cipher rights: array type %s.%s has an independent ACL", schema, object.Name)
		}
		want := expected[object.Kind+":"+object.Name+"("+object.Arguments+")"].Serving
		var actual []string
		for _, acl := range object.ACL {
			if acl.Role == "cipher_migrate" {
				continue
			}
			if acl.Role != "cipher_serving" || acl.GrantOption {
				return fmt.Errorf("cipher rights: %s.%s unexpected ACL %+v", schema, object.Name, acl)
			}
			actual = append(actual, acl.Privilege)
		}
		slices.Sort(actual)
		want = slices.Clone(want)
		slices.Sort(want)
		if !slices.Equal(actual, want) {
			return fmt.Errorf("cipher rights: %s.%s serving ACL %v, want %v", schema, object.Name, actual, want)
		}
	}
	var problem string
	if err := db.QueryRow(ctx, databaseRightsBoundary, schema).Scan(&problem); err != nil {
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
