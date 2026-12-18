//go:build multiprocess && databaseroles

package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

type roleACL struct {
	Role        string `json:"role"`
	Grantor     string `json:"grantor"`
	Privilege   string `json:"privilege"`
	GrantOption bool   `json:"grant_option"`
}

type roleObject struct {
	Identity        string          `json:"identity"`
	CatalogIdentity string          `json:"catalog_identity"`
	Name            string          `json:"name"`
	Kind            string          `json:"kind"`
	Arguments       string          `json:"arguments"`
	Owner           string          `json:"owner"`
	Parent          string          `json:"parent"`
	Extension       string          `json:"extension"`
	SecurityDefiner bool            `json:"security_definer"`
	ACL             []roleACL       `json:"acl"`
	RawACL          []roleACL       `json:"raw_acl"`
	RawTypACL       *string         `json:"raw_typacl"`
	ExtensionSafe   bool            `json:"extension_safe"`
	Routine         *roleRoutine    `json:"routine"`
	ViewDefinition  *string         `json:"view_definition"`
	RelationFacts   json.RawMessage `json:"relation_facts"`
	Relation        *roleRelation   `json:"relation"`
}

type roleCatalog struct {
	Format        string          `json:"format"`
	ServerVersion int             `json:"server_version_num"`
	Observer      json.RawMessage `json:"observer"`
	Database      struct {
		Name  string    `json:"name"`
		Owner string    `json:"owner"`
		ACL   []roleACL `json:"acl"`
	} `json:"database"`
	Schema struct {
		Name  string    `json:"name"`
		Owner string    `json:"owner"`
		ACL   []roleACL `json:"acl"`
	} `json:"schema"`
	Objects []roleObject `json:"objects"`
	Schemas []struct {
		Name  string    `json:"name"`
		Owner string    `json:"owner"`
		ACL   []roleACL `json:"acl"`
	} `json:"schemas"`
	ExtraObjects []struct {
		Identity      string `json:"identity"`
		Kind          string `json:"kind"`
		Owner         string `json:"owner"`
		Extension     string `json:"extension"`
		ExtensionSafe bool   `json:"extension_safe"`
	} `json:"extra_objects"`
	Roles []struct {
		Name            string `json:"name"`
		Login           bool   `json:"login"`
		Superuser       bool   `json:"superuser"`
		CreateDB        bool   `json:"createdb"`
		CreateRole      bool   `json:"createrole"`
		Inherit         bool   `json:"inherit"`
		Replication     bool   `json:"replication"`
		BypassRLS       bool   `json:"bypassrls"`
		ConnectionLimit int    `json:"connection_limit"`
	} `json:"roles"`
	Memberships []struct {
		Role    string `json:"role"`
		Member  string `json:"member"`
		Grantor string `json:"grantor"`
		Admin   bool   `json:"admin"`
		Inherit bool   `json:"inherit"`
		Set     bool   `json:"set"`
	} `json:"memberships"`
	Reachable []struct {
		Seed string   `json:"seed"`
		E    []string `json:"E"`
		P    []string `json:"P"`
	} `json:"reachable"`
	Effective []struct {
		Identity  string `json:"identity"`
		Object    string `json:"object"`
		Kind      string `json:"kind"`
		Privilege string `json:"privilege"`
		Allowed   bool   `json:"allowed"`
	} `json:"effective"`
	IdentityRights []struct {
		Identity             string `json:"identity"`
		SchemaUsage          bool   `json:"schema_usage"`
		SchemaCreate         bool   `json:"schema_create"`
		SchemaCreateGrant    bool   `json:"schema_create_grant"`
		DatabaseConnect      bool   `json:"database_connect"`
		DatabaseCreate       bool   `json:"database_create"`
		DatabaseTemporary    bool   `json:"database_temporary"`
		ParameterSet         bool   `json:"parameter_set"`
		ParameterAlterSystem bool   `json:"parameter_alter_system"`
	} `json:"identity_rights"`
	Defaults []struct {
		Owner   string    `json:"owner"`
		Schema  string    `json:"schema"`
		Kind    string    `json:"kind"`
		Entries []roleACL `json:"entries"`
	} `json:"defaults"`
	Parameters []struct {
		Name    string    `json:"name"`
		Entries []roleACL `json:"entries"`
	} `json:"parameters"`
	ColumnACLs []struct {
		Identity string    `json:"identity"`
		Entries  []roleACL `json:"entries"`
	} `json:"column_acls"`
	Settings    []json.RawMessage `json:"settings"`
	Columns     []json.RawMessage `json:"columns"`
	Constraints []json.RawMessage `json:"constraints"`
	Triggers    []json.RawMessage `json:"triggers"`
	Indexes     []struct {
		Identity   string `json:"identity"`
		Parent     string `json:"parent"`
		Valid      bool   `json:"valid"`
		Ready      bool   `json:"ready"`
		Live       bool   `json:"live"`
		Definition string `json:"definition"`
	} `json:"indexes"`
	Functions            []json.RawMessage `json:"functions"`
	Extensions           []json.RawMessage `json:"extensions"`
	Dependencies         []json.RawMessage `json:"dependencies"`
	Versions             []json.RawMessage `json:"versions"`
	VersionHistorySHA256 string            `json:"version_history_sha256,omitempty"`
	CreationSQLSHA256    string            `json:"creation_sql_sha256"`
}

type roleRoutine struct {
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

type rolePolicyObject struct {
	Identity      string       `json:"identity"`
	Name          string       `json:"name"`
	Kind          string       `json:"kind"`
	Arguments     string       `json:"arguments"`
	Owner         string       `json:"owner"`
	Public        []string     `json:"public"`
	Serving       []string     `json:"serving"`
	Compatibility []string     `json:"compatibility"`
	Routine       *roleRoutine `json:"routine,omitempty"`
	Created       int64        `json:"created"`
	Dropped       int64        `json:"dropped"`
}

type roleMetadata struct {
	Schema      string              `json:"schema"`
	Presence    string              `json:"presence"`
	SchemaOwner string              `json:"schema_owner"`
	SchemaACL   map[string][]string `json:"schema_acl"`
	Objects     []struct {
		Name       string              `json:"name"`
		Kind       string              `json:"kind"`
		Owner      string              `json:"owner"`
		ACL        map[string][]string `json:"acl"`
		Columns    []string            `json:"columns"`
		Definition string              `json:"definition"`
	} `json:"objects"`
}

type rolePartitionedAudit struct {
	Root                   string               `json:"root"`
	UnpartitionedKind      string               `json:"unpartitioned_kind"`
	PartitionedKind        string               `json:"partitioned_kind"`
	PartitionKind          string               `json:"partition_kind"`
	PartitionKey           string               `json:"partition_key"`
	MinimumPartitions      int                  `json:"minimum_partitions"`
	MinimumMonthPartitions int                  `json:"minimum_month_partitions"`
	HistoryBoundPrefix     string               `json:"history_bound_prefix"`
	DefaultBound           string               `json:"default_bound"`
	RightsFrom             string               `json:"rights_from"`
	RefusalTriggers        []roleRefusalTrigger `json:"refusal_triggers"`
	Objects                []rolePolicyObject   `json:"objects"`
}

type roleRelation struct {
	IsPartition    bool                 `json:"is_partition"`
	Parents        []string             `json:"parents"`
	Detaching      bool                 `json:"detaching"`
	PartitionKey   string               `json:"partition_key"`
	Bound          string               `json:"bound"`
	PartitionCount int                  `json:"partition_count"`
	ColumnACL      bool                 `json:"column_acl"`
	Triggers       []roleRefusalTrigger `json:"triggers"`
}

type roleRefusalTrigger struct {
	Name              string `json:"name"`
	Function          string `json:"function"`
	Type              int    `json:"type"`
	Enabled           string `json:"enabled"`
	Constraint        bool   `json:"constraint"`
	Deferrable        bool   `json:"deferrable"`
	InitiallyDeferred bool   `json:"initially_deferred"`
	Arguments         string `json:"arguments"`
	Columns           string `json:"columns"`
	When              bool   `json:"when"`
}

type roleInventory struct {
	Format                   string               `json:"format"`
	MigrationDigest          string               `json:"migration_set_digest"`
	SourceSchema             string               `json:"source_schema"`
	MigrationRole            string               `json:"migration_role"`
	ServingRole              string               `json:"serving_role"`
	Objects                  []rolePolicyObject   `json:"objects"`
	TransientObjects         []rolePolicyObject   `json:"transient_objects"`
	DeploymentMetadata       []roleMetadata       `json:"deployment_metadata"`
	SecurityDefinerAllowlist []string             `json:"security_definer_allowlist"`
	PartitionedAudit         rolePartitionedAudit `json:"partitioned_audit"`
	NamedExclusions          []struct {
		Identities []string `json:"identities"`
		Kind       string   `json:"kind"`
		Extension  string   `json:"extension"`
	} `json:"named_exclusions"`
	Defaults []struct {
		Scope   string   `json:"scope"`
		Kind    string   `json:"kind"`
		Owner   string   `json:"owner"`
		Public  []string `json:"public"`
		Serving []string `json:"serving"`
	} `json:"defaults"`
	Database struct {
		Migration []string `json:"migration"`
		Serving   []string `json:"serving"`
	} `json:"database"`
	Schema struct {
		Migration []string `json:"migration"`
		Serving   []string `json:"serving"`
	} `json:"schema"`
}

// This validator consumes the binary's canonical policy, not another grant
// registry. The absolute serving limits remain assertions even if a mutant
// widens the writer. It inventories the whole exported set before ACL checks.
func roleCatalogProblems(t *testing.T, inventoryPath string, catalog roleCatalog, logins []string, complete bool) []string {
	t.Helper()
	var policy roleInventory
	roleReadJSON(t, inventoryPath, &policy)
	if policy.Format != "cipher-database-rights/1" || policy.SourceSchema != "public" || policy.MigrationRole != "cipher_migrate" || policy.ServingRole != "cipher_serving" {
		t.Fatal("unsupported canonical rights policy")
	}
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	expected := map[string]int{}
	var formProblems []string
	policy.Objects, formProblems = roleAuditFormObjects(policy, catalog)
	problems = append(problems, formProblems...)
	for _, object := range policy.TransientObjects {
		if !complete && roleVersionHas(catalog, fmt.Sprint(object.Created)) && !roleVersionHas(catalog, fmt.Sprint(object.Dropped)) {
			policy.Objects = append(policy.Objects, object)
		}
	}
	metadata, metadataSchemaACL, metadataProblems := roleMetadataObjects(policy, catalog)
	problems = append(problems, metadataProblems...)
	for i, object := range policy.Objects {
		if _, exists := expected[object.Identity]; exists {
			t.Fatal("duplicate canonical policy object")
		}
		expected[object.Identity] = i
		if object.Owner != policy.MigrationRole || len(object.Public) > 0 || !slices.Equal(object.Serving, object.Compatibility) {
			add("invalid policy owner/PUBLIC/compatibility for %s", object.Identity)
		}
		if object.Kind == "table" || object.Kind == "partitioned_table" || object.Kind == "view" || object.Kind == "materialized_view" {
			for _, right := range object.Serving {
				if !slices.Contains([]string{"SELECT", "INSERT", "UPDATE", "DELETE"}, right) {
					add("excess policy table privilege %s %s", object.Identity, right)
				}
			}
		}
		if object.Identity == "public.audit" && !roleStringSet(object.Serving, []string{"SELECT", "INSERT"}) {
			add("audit policy exceeds INSERT/SELECT")
		}
	}
	actual := map[string]roleObject{}
	for _, object := range catalog.Objects {
		actual[object.Identity] = object
	}
	seen := map[string]bool{}
	for _, object := range catalog.Objects {
		if roleNamedExtension(policy, catalog, object) {
			continue
		}
		if object.Extension != "" {
			add("unknown or unsafe extension member %s (%s)", object.Identity, object.Extension)
			continue
		}
		_, listed := expected[object.Identity]
		partition := listed && object.Relation != nil && object.Relation.IsPartition && object.Parent == policy.SourceSchema+"."+policy.PartitionedAudit.Root
		if object.Parent != "" && !partition {
			if !slices.Contains([]string{"index", "row_type", "array_type", "toast"}, object.Kind) {
				add("unknown dependent kind %s", object.Identity)
			}
			if _, exists := actual[object.Parent]; !exists {
				add("orphan dependent %s -> %s", object.Identity, object.Parent)
			}
		} else {
			index, exists := expected[object.Identity]
			if !exists {
				if _, ok := metadata[object.Identity]; !ok {
					add("unknown application object %s", object.Identity)
				}
			} else if policy.Objects[index].Kind != object.Kind {
				add("application kind mismatch %s", object.Identity)
			}
			seen[object.Identity] = true
		}
	}
	if complete {
		for identity := range expected {
			if !seen[identity] {
				add("missing application object %s", identity)
			}
		}
	}
	for _, object := range catalog.ExtraObjects {
		if !roleNamedExclusion(policy, object.Kind, object.Identity, object.Extension) || !object.ExtensionSafe {
			add("unmatched additional application object %s", object.Identity)
		}
	}
	for _, object := range catalog.Objects {
		if roleNamedExtension(policy, catalog, object) {
			continue
		}
		if object.Owner != policy.MigrationRole {
			add("%s owner is %s", object.Identity, object.Owner)
		}
		index, listed := expected[object.Identity]
		if listed && policy.Objects[index].Routine != nil {
			want := *policy.Objects[index].Routine
			want.Settings = slices.Clone(want.Settings)
			for i := range want.Settings {
				want.Settings[i] = strings.ReplaceAll(want.Settings[i], "__SCHEMA__", "public")
			}
			left, _ := json.Marshal(object.Routine)
			right, _ := json.Marshal(want)
			if string(left) != string(right) {
				add("unsafe helper definition %s", object.Identity)
			}
		}
		if object.SecurityDefiner && (!listed || policy.Objects[index].Routine == nil || !policy.Objects[index].Routine.SecurityDefiner || object.Identity != "public.audit_source_generation()" || !slices.Contains(policy.SecurityDefinerAllowlist, object.Identity)) {
			add("unallowlisted SECURITY DEFINER %s", object.Identity)
		}
		if object.Kind == "array_type" && len(object.RawACL) > 0 {
			add("independent array ACL %s", object.Identity)
		}
		if allowed, ok := metadata[object.Identity]; ok {
			if !roleACLMatches(object.ACL, object.Owner, allowed) {
				add("unsafe deployment metadata ACL %s", object.Identity)
			}
			continue
		}
		var want []string
		if index, exists := expected[object.Identity]; exists {
			want = policy.Objects[index].Serving
		}
		var got []string
		for _, acl := range object.ACL {
			if acl.Role == object.Owner {
				continue
			}
			if acl.Role != policy.ServingRole || acl.GrantOption {
				add("unexpected raw/effective ACL %s %s %s", object.Identity, acl.Role, acl.Privilege)
			}
			if acl.Role == policy.ServingRole {
				got = append(got, acl.Privilege)
			}
		}
		if !roleStringSet(got, want) {
			add("%s serving ACL %v, want %v", object.Identity, got, want)
		}
	}
	for _, column := range catalog.ColumnACLs {
		for _, acl := range column.Entries {
			if acl.Role != policy.MigrationRole {
				add("unexpected column ACL %s", column.Identity)
			}
		}
	}
	for _, right := range catalog.Effective {
		if !slices.Contains(logins, right.Identity) {
			continue
		}
		object, exists := actual[right.Object]
		if !exists || roleNamedExtension(policy, catalog, object) {
			continue
		}
		var want []string
		if index, exists := expected[right.Object]; exists {
			want = policy.Objects[index].Serving
		}
		if allowed, ok := metadata[object.Identity]; ok {
			want = allowed[policy.ServingRole]
		}
		if right.Allowed != slices.Contains(want, right.Privilege) {
			add("%s effective %s on %s = %t", right.Identity, right.Privilege, right.Object, right.Allowed)
		}
	}
	fixed := map[string]bool{}
	for _, role := range catalog.Roles {
		if role.Name == policy.MigrationRole || role.Name == policy.ServingRole {
			fixed[role.Name] = true
			if role.Login || role.Superuser || role.CreateDB || role.CreateRole || role.Replication || role.BypassRLS {
				add("unsafe fixed role %s", role.Name)
			}
		}
	}
	if len(fixed) != 2 {
		add("both fixed NOLOGIN roles are required")
	}
	for _, edge := range catalog.Memberships {
		if fixed[edge.Member] {
			add("fixed role %s has membership in %s", edge.Member, edge.Role)
		}
	}
	for _, login := range logins {
		found := false
		for _, reach := range catalog.Reachable {
			if reach.Seed != login {
				continue
			}
			found = true
			for _, name := range append(slices.Clone(reach.E), reach.P...) {
				if slices.Contains([]string{policy.MigrationRole, "pg_database_owner", "cloudsqlsuperuser", "rds_superuser", "pg_write_all_data", "pg_execute_server_program"}, name) {
					add("%s E/P reaches %s", login, name)
				}
				for _, role := range catalog.Roles {
					if role.Name == name && (role.Superuser || role.CreateRole || role.BypassRLS) {
						add("%s E/P reaches administrator %s", login, name)
					}
				}
				for _, object := range catalog.Objects {
					if object.Owner == name {
						add("%s E/P owns %s", login, object.Identity)
					}
				}
				if name == catalog.Schema.Owner || name == catalog.Database.Owner {
					add("%s E/P reaches schema/database owner %s", login, name)
				}
			}
		}
		if !found {
			add("missing E/P closure for %s", login)
		}
		found = false
		for _, right := range catalog.IdentityRights {
			if right.Identity != login {
				continue
			}
			found = true
			if !right.SchemaUsage || !right.DatabaseConnect || right.SchemaCreate || right.SchemaCreateGrant || right.DatabaseCreate || right.DatabaseTemporary || right.ParameterSet || right.ParameterAlterSystem {
				add("unsafe or incomplete effective boundary for %s", login)
			}
		}
		if !found {
			add("missing per-identity rights for %s", login)
		}
	}
	if catalog.Schema.Owner == policy.MigrationRole || catalog.Schema.Owner == policy.ServingRole || catalog.Database.Owner == policy.MigrationRole || catalog.Database.Owner == policy.ServingRole {
		add("application roles own schema/database")
	}
	for _, acl := range catalog.Schema.ACL {
		if acl.Role == catalog.Schema.Owner {
			continue
		}
		want := policy.Schema.Serving
		if rights, ok := metadataSchemaACL[acl.Role]; ok {
			want = rights
		} else if acl.Role == policy.MigrationRole {
			want = policy.Schema.Migration
		} else if acl.Role != policy.ServingRole {
			add("unexpected schema grantee %s", acl.Role)
		}
		if acl.GrantOption || !slices.Contains(want, acl.Privilege) {
			add("excess schema ACL %s %s", acl.Role, acl.Privilege)
		}
	}
	for _, acl := range catalog.Database.ACL {
		if acl.Role == catalog.Database.Owner {
			continue
		}
		want := policy.Database.Serving
		migrationLogin := acl.Role == policy.MigrationRole
		for _, reach := range catalog.Reachable {
			if reach.Seed == acl.Role && slices.Contains(reach.E, policy.MigrationRole) {
				migrationLogin = true
			}
		}
		if migrationLogin {
			want = policy.Database.Migration
		}
		if acl.Role == "PUBLIC" || acl.GrantOption || !slices.Contains(want, acl.Privilege) {
			add("excess database ACL %s %s", acl.Role, acl.Privilege)
		}
	}
	for _, role := range []string{policy.MigrationRole, policy.ServingRole} {
		var schemaRights, databaseRights []string
		for _, acl := range catalog.Schema.ACL {
			if acl.Role == role {
				schemaRights = append(schemaRights, acl.Privilege)
			}
		}
		for _, acl := range catalog.Database.ACL {
			if acl.Role == role {
				databaseRights = append(databaseRights, acl.Privilege)
			}
		}
		wantSchema, wantDatabase := policy.Schema.Serving, policy.Database.Serving
		if role == policy.MigrationRole {
			wantSchema, wantDatabase = policy.Schema.Migration, policy.Database.Migration
		}
		if !roleStringSet(schemaRights, wantSchema) || !roleStringSet(databaseRights, wantDatabase) {
			add("missing/excess exact schema/database rights for %s", role)
		}
	}
	global := map[string]bool{}
	for _, defaults := range catalog.Defaults {
		if defaults.Owner != policy.MigrationRole {
			continue
		}
		if defaults.Schema == "global" {
			global[defaults.Kind] = true
		}
		for _, acl := range defaults.Entries {
			if acl.Role != policy.MigrationRole {
				add("unsafe %s/%s default for %s", defaults.Schema, defaults.Kind, acl.Role)
			}
		}
	}
	if !global["f"] || !global["T"] {
		add("missing global PUBLIC function/type default revocation")
	}
	for _, parameter := range catalog.Parameters {
		for _, acl := range parameter.Entries {
			if acl.Role == "PUBLIC" || acl.Role == policy.MigrationRole || acl.Role == policy.ServingRole || slices.Contains(logins, acl.Role) {
				add("delegated parameter %s for %s", parameter.Name, acl.Role)
			}
		}
	}
	for _, index := range catalog.Indexes {
		if !index.Valid || !index.Ready || !index.Live {
			add("invalid/incomplete index %s", index.Identity)
		}
	}
	return problems
}

// Resolve the emitted application form independently of the production guard.
// No partition name or additional table privilege is declared in this reader.
func roleAuditFormObjects(policy roleInventory, catalog roleCatalog) ([]rolePolicyObject, []string) {
	objects := slices.Clone(policy.Objects)
	form := policy.PartitionedAudit
	var root *roleObject
	helpers := false
	for i := range catalog.Objects {
		actual := &catalog.Objects[i]
		if actual.Name == form.Root && actual.Relation != nil {
			root = actual
		}
		if slices.ContainsFunc(form.Objects, func(want rolePolicyObject) bool { return want.Name == actual.Name }) {
			helpers = true
		}
	}
	if root == nil || root.Kind == form.UnpartitionedKind {
		if helpers || (root != nil && (root.Parent != "" || root.Relation.IsPartition || len(root.Relation.Parents) != 0 || root.Relation.PartitionCount != 0)) {
			return objects, []string{"incomplete or mixed audit application form"}
		}
		return objects, nil
	}
	var problems []string
	if root.Kind != form.PartitionedKind || root.Parent != "" || root.Relation.IsPartition ||
		len(root.Relation.Parents) != 0 || root.Relation.PartitionKey != form.PartitionKey || root.Relation.ColumnACL {
		problems = append(problems, "unsupported partitioned audit application form")
	}
	var rights rolePolicyObject
	for i := range objects {
		if objects[i].Name == form.RightsFrom && objects[i].Kind == form.UnpartitionedKind {
			rights = objects[i]
			objects[i].Kind = form.PartitionedKind
		}
	}
	if rights.Name == "" || form.Root != form.RightsFrom {
		return objects, append(problems, "missing canonical audit rights")
	}
	objects = append(objects, form.Objects...)
	for _, helper := range form.Objects {
		if !slices.ContainsFunc(catalog.Objects, func(actual roleObject) bool {
			return actual.Parent == "" && actual.Kind == helper.Kind && actual.Name == helper.Name && actual.Arguments == helper.Arguments
		}) {
			problems = append(problems, "missing partition helper "+helper.Identity)
		}
	}
	checkRefusals := func(actual roleObject) {
		if len(actual.Relation.Triggers) != len(form.RefusalTriggers) {
			problems = append(problems, "incomplete audit refusal triggers "+actual.Identity)
		}
		for _, trigger := range form.RefusalTriggers {
			trigger.Function = policy.SourceSchema + "." + trigger.Function
			if !slices.Contains(actual.Relation.Triggers, trigger) {
				problems = append(problems, "unsafe audit refusal trigger "+actual.Identity+"."+trigger.Name)
			}
		}
	}
	checkRefusals(*root)
	parts, history, months, defaults := 0, 0, 0, 0
	for _, actual := range catalog.Objects {
		if actual.Parent != root.Identity || actual.Relation == nil || !actual.Relation.IsPartition {
			continue
		}
		relation := actual.Relation
		if actual.Kind != form.PartitionKind || relation.Detaching || !slices.Equal(relation.Parents, []string{root.Identity}) || relation.PartitionCount != 0 || relation.ColumnACL {
			problems = append(problems, "unsafe audit partition "+actual.Identity)
		}
		part := rights
		part.Name, part.Identity, part.Kind = actual.Name, actual.Identity, actual.Kind
		objects = append(objects, part)
		parts++
		switch {
		case relation.Bound == form.DefaultBound:
			defaults++
		case strings.HasPrefix(relation.Bound, form.HistoryBoundPrefix):
			history++
		case strings.HasPrefix(relation.Bound, "FOR VALUES FROM ("):
			months++
		default:
			problems = append(problems, "unsupported audit partition bound "+actual.Identity)
		}
		checkRefusals(actual)
	}
	if parts != root.Relation.PartitionCount || parts < form.MinimumPartitions || history != 1 || defaults != 1 || months < form.MinimumMonthPartitions {
		problems = append(problems, "incomplete partitioned audit history/month/default coverage")
	}
	return objects, problems
}

func roleACLMatches(acls []roleACL, owner string, want map[string][]string) bool {
	got := map[string][]string{}
	for _, acl := range acls {
		if acl.Role == owner {
			continue
		}
		if acl.GrantOption {
			return false
		}
		got[acl.Role] = append(got[acl.Role], acl.Privilege)
	}
	if len(got) != len(want) {
		return false
	}
	for role, rights := range want {
		if !roleStringSet(got[role], rights) {
			return false
		}
	}
	return true
}

func roleNamedExclusion(policy roleInventory, kind, identity, extension string) bool {
	if extension == "" {
		return false
	}
	kind = strings.ReplaceAll(kind, " ", "_")
	if kind == "array_type" {
		kind = "type"
	}
	for _, exclusion := range policy.NamedExclusions {
		if exclusion.Extension != extension || exclusion.Kind != kind {
			continue
		}
		if slices.Contains(exclusion.Identities, identity) {
			return true
		}
	}
	return false
}

func roleNamedExtension(policy roleInventory, catalog roleCatalog, object roleObject) bool {
	if object.Kind == "array_type" {
		for _, parent := range catalog.Objects {
			if parent.Identity == object.Parent && parent.Extension != "" {
				id := object.CatalogIdentity
				if id == "" {
					id = parent.Identity + "[]"
				}
				return parent.ExtensionSafe && !parent.SecurityDefiner && roleNamedExclusion(policy, "type", id, parent.Extension) && len(object.RawACL) == 0
			}
		}
	}
	if object.Extension != "" {
		id := object.CatalogIdentity
		if id == "" {
			id = object.Identity
		}
		return object.ExtensionSafe && !object.SecurityDefiner && roleNamedExclusion(policy, object.Kind, id, object.Extension)
	}
	return false
}

func roleMetadataObjects(policy roleInventory, catalog roleCatalog) (map[string]map[string][]string, map[string][]string, []string) {
	admitted := map[string]map[string][]string{}
	schemaACL := map[string][]string{}
	var problems []string
	for _, group := range policy.DeploymentMetadata {
		schema := strings.ReplaceAll(group.Schema, "__SCHEMA__", "public")
		present := 0
		for _, want := range group.Objects {
			if roleHasCatalogObject(catalog, schema+"."+want.Name, want.Owner) {
				present++
			}
		}
		exists := slices.ContainsFunc(catalog.Schemas, func(s struct {
			Name  string    `json:"name"`
			Owner string    `json:"owner"`
			ACL   []roleACL `json:"acl"`
		}) bool {
			return s.Name == schema
		})
		if !exists || (present == 0 && group.Presence == "optional_complete_group") {
			continue
		}
		if present != len(group.Objects) {
			problems = append(problems, "incomplete deployment metadata "+schema)
		}
		for _, actual := range catalog.Schemas {
			if actual.Name != schema {
				continue
			}
			if group.SchemaOwner != "administrator" && actual.Owner != group.SchemaOwner {
				problems = append(problems, "unsafe metadata schema owner "+schema)
			}
			if schema != "public" && !roleACLMatches(actual.ACL, actual.Owner, group.SchemaACL) {
				problems = append(problems, "unsafe metadata schema ACL "+schema)
			}
		}
		if schema == "public" {
			for role, rights := range group.SchemaACL {
				schemaACL[role] = rights
			}
		}
		for _, want := range group.Objects {
			identity := schema + "." + want.Name
			admitted[identity] = want.ACL
			for _, actual := range catalog.Objects {
				if actual.Identity != identity {
					continue
				}
				if actual.Owner != want.Owner || actual.Kind != want.Kind {
					problems = append(problems, "unsafe metadata identity "+identity)
				}
				if want.Definition != "" {
					normalize := func(s string) string {
						return strings.ToLower(strings.Join(strings.Fields(strings.NewReplacer("public.", "", "audit.", "", "audit_generation_registry.", "").Replace(s)), ""))
					}
					if actual.ViewDefinition == nil || normalize(*actual.ViewDefinition) != normalize(want.Definition) {
						problems = append(problems, "unsafe metadata view "+identity)
					}
				}
				if len(want.Columns) > 0 {
					var columns []string
					for _, raw := range catalog.Columns {
						var column struct {
							Relation string `json:"relation"`
							Name     string `json:"name"`
							Type     string `json:"type"`
						}
						if json.Unmarshal(raw, &column) == nil && column.Relation == identity {
							columns = append(columns, column.Name+":"+column.Type)
						}
					}
					if !slices.Equal(columns, want.Columns) {
						problems = append(problems, "unsafe metadata columns "+identity)
					}
				}
			}
		}
	}
	return admitted, schemaACL, problems
}

func roleStringSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func roleHasCatalogObject(catalog roleCatalog, identity, owner string) bool {
	return slices.ContainsFunc(catalog.Objects, func(object roleObject) bool { return object.Identity == identity && object.Owner == owner })
}

func TestCipherRoleCatalogCapture(t *testing.T) {
	// Not parallel: the capture mode owns all its isolated native PostgreSQL clusters.
	in := roleInputsFor(t)
	runtimeProperties(t, "catalog-capture")
	rows := in.rows(t)
	for _, group := range []struct {
		name     string
		rows     []roleRow
		migrated bool
	}{{"bootstrap", rows.Bootstrap, false}, {"authority", rows.Authority, true}, {"catalog", rows.Catalog, true}} {
		for _, row := range group.rows {
			t.Run(group.name+"/"+row.Name, func(t *testing.T) {
				f := newRoleFixture(t, in, true)
				if group.name == "bootstrap" && strings.HasPrefix(row.Name, "wrong-") {
					f.oldLogin(t)
				}
				if group.migrated {
					roleRequireHeadMigration(t, in, f)
				}
				prefix := "captures/" + group.name + "/" + row.Name
				before := f.capture(t, in, prefix+"/before")
				f.exec(t, f.substitute(row.SQL))
				after := f.capture(t, in, prefix+"/after")
				captured := len(before.Objects) > 0
				if group.name == "bootstrap" {
					captured = len(after.Roles) > 0 && !roleSameCatalog(before, after)
				}
				in.e.judge("catalog-capture", group.name+"/"+row.Name, captured, "complete shared catalog, E/P closure, per-identity effective rights and credential-free creation SQL; every bootstrap mutation changes the captured catalog", map[string]any{"before_objects": len(before.Objects), "after_objects": len(after.Objects), "before_versions": len(before.Versions), "after_versions": len(after.Versions), "server_version_num": after.ServerVersion, "E_P_seeds": len(after.Reachable), "effective_rows": len(after.Effective), "catalog_changed": !roleSameCatalog(before, after)})
			})
		}
	}
	roleComplete(in)
}

func roleRequireHeadMigration(t *testing.T, in roleInputs, f *roleFixture) {
	t.Helper()
	result := roleMigrate(t, roleSetupBroker(t, in), f.migrationURL, "")
	if result.Exit != 0 || !result.Applied {
		t.Fatal("fixture preparation did not migrate; not a caught target control")
	}
}

func roleSetupBroker(t *testing.T, in roleInputs) string {
	t.Helper()
	// The rights-writer mutant deliberately changes its frozen migration's
	// bytes. Prepare its scenarios with those same bytes, so a checksum
	// mismatch cannot masquerade as the intended excess-ACL observation.
	if in.label == "excess-table-grants" {
		return in.path(t, in.target.Broker)
	}
	return in.path(t, in.head.Broker)
}

func roleCatalogMatrix(t *testing.T, in roleInputs) {
	t.Helper()
	for _, row := range in.rows(t).Catalog {
		t.Run("catalog-"+row.Name, func(t *testing.T) {
			f := newRoleFixture(t, in, true)
			prepared := roleMigrate(t, in.path(t, in.head.Broker), f.migrationURL, "")
			if prepared.Exit != 0 || !prepared.Applied {
				t.Fatal("independent safe catalog-matrix preparation failed")
			}
			before := f.capture(t, in, "catalog-matrix/"+row.Name+"/before")
			safe := roleCatalogProblems(t, in.path(t, in.head.Inventory), before, []string{f.serving}, true)
			f.exec(t, f.substitute(row.SQL))
			after := f.capture(t, in, "catalog-matrix/"+row.Name+"/after")
			defects := roleCatalogProblems(t, in.path(t, in.head.Inventory), after, []string{f.serving}, true)
			in.e.judge("catalog-matrix", row.Name, len(safe) == 0 && len(defects) > 0, "same complete policy validator accepts safe export and rejects the planted PUBLIC/default/ACL/completeness defect", map[string]any{"safe_problems": safe, "mutated_problems": defects, "mutation_changed_catalog": !roleSameCatalog(before, after)})
		})
	}
}

func roleVersionHas(catalog roleCatalog, version string) bool {
	for _, row := range catalog.Versions {
		var value map[string]json.RawMessage
		if json.Unmarshal(row, &value) == nil && strings.Trim(string(value["version"]), "\"") == version {
			return true
		}
	}
	return false
}
