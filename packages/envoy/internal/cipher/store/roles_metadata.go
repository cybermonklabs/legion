package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

type deploymentMetadata struct {
	Schema      string              `json:"schema"`
	Presence    string              `json:"presence"`
	SchemaOwner string              `json:"schema_owner"`
	SchemaACL   map[string][]string `json:"schema_acl"`
	Objects     []metadataObject    `json:"objects"`
	schemaACL   []byte
}

type metadataObject struct {
	DatabaseObjectRights
	ACL        map[string][]string `json:"acl"`
	Columns    []string            `json:"columns"`
	Definition string              `json:"definition"`
}

// Deployment metadata is optional only as a complete named interface. Its owner,
// schema grants and read-only object grants are never repaired by application SQL.
func (g *rightsGuard) metadata(ctx context.Context, db rightsQuerier, bound string, application []catalogRight) (map[string]DatabaseObjectRights, error) {
	admitted := make(map[string]DatabaseObjectRights)
	for _, group := range g.policy.metadata {
		schema := strings.ReplaceAll(group.Schema, "__SCHEMA__", bound)
		catalog := application
		var exists bool
		if err := db.QueryRow(ctx, `select exists(select from pg_catalog.pg_namespace where nspname=$1)`, schema).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		if schema != bound {
			var err error
			catalog, err = collectDatabaseRights(ctx, db, schema)
			if err != nil {
				return nil, err
			}
		}
		present := 0
		for _, want := range group.Objects {
			if slices.ContainsFunc(catalog, func(o catalogRight) bool { return o.Name == want.Name && o.Parent == "" }) {
				present++
			}
		}
		if present == 0 && group.Presence == "optional_complete_group" {
			for role := range group.SchemaACL {
				var granted bool
				if err := db.QueryRow(ctx, `select exists(select from pg_catalog.pg_namespace n,
				 lateral pg_catalog.aclexplode(n.nspacl) a join pg_catalog.pg_roles r on r.oid=a.grantee
				 where n.nspname=$1 and r.rolname=$2)`, schema, role).Scan(&granted); err != nil {
					return nil, err
				}
				if granted {
					return nil, fmt.Errorf("cipher rights: metadata schema grant for %s requires its complete projection group", role)
				}
			}
			continue
		}
		if present != len(group.Objects) {
			return nil, fmt.Errorf("cipher rights: incomplete deployment metadata in schema %s", schema)
		}
		var safeSchema bool
		if err := db.QueryRow(ctx, `select ($2='administrator' or pg_catalog.pg_get_userbyid(n.nspowner)=$2)
		 and (not $3::boolean or not exists(
		 select from pg_catalog.aclexplode(coalesce(n.nspacl,pg_catalog.acldefault('n',n.nspowner))) a
		 where a.grantee<>n.nspowner and (a.grantee=0 or a.is_grantable or not exists(
		 select from jsonb_each($4::jsonb) expected(role,rights) join pg_catalog.pg_roles r on r.rolname=expected.role
		 where r.oid=a.grantee and expected.rights ? a.privilege_type))))
		 from pg_catalog.pg_namespace n where n.nspname=$1`, schema, group.SchemaOwner, schema != bound, group.schemaACL).Scan(&safeSchema); err != nil {
			return nil, err
		}
		if !safeSchema {
			return nil, fmt.Errorf("cipher rights: unsafe metadata schema owner or ACL for %s", schema)
		}
		for role, rights := range group.SchemaACL {
			for _, right := range rights {
				var granted bool
				if err := db.QueryRow(ctx, `select coalesce((select pg_catalog.has_schema_privilege(r.oid,n.oid,$3)
				 from pg_catalog.pg_roles r,pg_catalog.pg_namespace n where r.rolname=$2 and n.nspname=$1),false)`, schema, role, right).Scan(&granted); err != nil || !granted {
					return nil, fmt.Errorf("cipher rights: metadata schema %s missing %s %s", schema, role, right)
				}
			}
		}
		classified := make(map[string]bool)
		for _, want := range group.Objects {
			index := slices.IndexFunc(catalog, func(o catalogRight) bool { return o.Name == want.Name && o.Parent == "" })
			actual := catalog[index]
			if actual.Kind != want.Kind || actual.Owner != want.Owner || actual.Extension != "" || actual.SecurityDefiner {
				return nil, fmt.Errorf("cipher rights: unsafe deployment metadata %s", actual.Identity)
			}
			if len(want.ACL) != 1 {
				return nil, fmt.Errorf("cipher rights: metadata policy requires one exact read-only principal")
			}
			for role, rights := range want.ACL {
				if err := checkObjectACL(schema, actual, want.Owner, role, rights); err != nil {
					return nil, err
				}
				if role == "cipher_drill_observer" {
					var safe bool
					if err := db.QueryRow(ctx, `select not (rolcanlogin or rolsuper or rolcreatedb or rolcreaterole or rolreplication or rolbypassrls)
					 and not exists(select from pg_catalog.pg_auth_members where member=r.oid)
					 from pg_catalog.pg_roles r where rolname=$1`, role).Scan(&safe); err != nil || !safe {
						return nil, fmt.Errorf("cipher rights: unsafe metadata observer role %s", role)
					}
				}
			}
			if len(want.Columns) != 0 {
				var columns []string
				var definition string
				if err := db.QueryRow(ctx, `select (select array_agg(a.attname||':'||pg_catalog.format_type(a.atttypid,a.atttypmod) order by a.attnum)
				 from pg_catalog.pg_attribute a where a.attrelid=c.oid and a.attnum>0 and not a.attisdropped),pg_catalog.pg_get_viewdef(c.oid,false)
				 from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid=c.relnamespace where n.nspname=$1 and c.relname=$2`, schema, want.Name).Scan(&columns, &definition); err != nil {
					return nil, err
				}
				normalized := strings.ReplaceAll(strings.Join(strings.Fields(definition), " "), "FROM "+schema+".", "FROM ")
				if !slices.Equal(columns, want.Columns) || normalized != want.Definition {
					return nil, fmt.Errorf("cipher rights: unsafe metadata projection %s", actual.Identity)
				}
			}
			classified[actual.Name] = true
			if schema == bound {
				admitted[objectRightsKey(actual.Kind, actual.Name, actual.Arguments)] = want.DatabaseObjectRights
			}
		}
		if schema == bound {
			continue // The application census also validates these dependents.
		}
		for range len(catalog) {
			for _, actual := range catalog {
				if !classified[actual.Name] && classified[actual.Parent] {
					if actual.Kind != "index" && actual.Kind != "row_type" && actual.Kind != "array_type" && actual.Kind != "toast" {
						return nil, fmt.Errorf("cipher rights: unsafe metadata dependent %s", actual.Identity)
					}
					if actual.Owner != g.policy.MigrationRole || actual.Extension != "" {
						return nil, fmt.Errorf("cipher rights: unsafe metadata dependent owner %s", actual.Identity)
					}
					if err := checkObjectACL(schema, actual, g.policy.MigrationRole, g.policy.ServingRole, nil); err != nil {
						return nil, err
					}
					classified[actual.Name] = true
				}
			}
		}
		for _, actual := range catalog {
			if !classified[actual.Name] {
				return nil, fmt.Errorf("cipher rights: unknown deployment metadata %s", actual.Identity)
			}
		}
	}
	return admitted, nil
}
