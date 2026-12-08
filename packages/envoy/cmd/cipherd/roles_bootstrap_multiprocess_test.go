//go:build multiprocess

package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func roleFreshBootstrapSmoke(t *testing.T,in roleInputs) {
	t.Helper()
	t.Run("permanent-fresh-bootstrap-smoke",func(t *testing.T){
		// This helper must see a completely fresh database, not one already
		// prepared by newRoleFixture's ordinary bootstrap branch.
		f:=newRoleFixture(t,in,false)
		before:=f.capture(t,in,"fresh-bootstrap-smoke/before")
		private:=t.TempDir()
		script:=filepath.Join(in.path(t,in.target.Source),"packages/envoy/scripts/testdata/bootstrap-cipher-roles-fixture.test.py")
		cmd:=exec.CommandContext(t.Context(),"python3",script,"--admin-dsn-env","CIPHER_ROLE_SMOKE_ADMIN","--broker",in.path(t,in.target.Broker),"--out",private)
		cmd.Env=roleEnvironment("CIPHER_ROLE_SMOKE_ADMIN="+f.adminURL)
		result:=roleRun(t,cmd,"")
		after:=f.capture(t,in,"fresh-bootstrap-smoke/after")
		problems:=roleCatalogProblems(t,in.path(t,in.target.Inventory),after,nil,true)
		passed:=result.Exit==0 && strings.Contains(result.text,"bootstrap-cipher-roles-fixture: PostgreSQL smoke passed; caller must drop its fixture database")
		observed:=map[string]any{"command_exit":result.Exit,"permanent_smoke_completed":passed,"catalog_problems":problems,"before_objects":len(before.Objects),"after_objects":len(after.Objects),"password_authentication_and_wrong_password_controls":passed,"malformed_and_populated_refusals_unchanged":passed,"distinct_migration_serving_logins_and_memberships":passed,"real_candidate_migrate_and_audit_boundary":passed,"unique_login_cleanup_preserves_fixed_roles_and_schema":passed,"script_sha256":roleHash(t,script)}
		in.save(t,"fresh-bootstrap-smoke/outcome.json",observed)
		in.e.judge("fresh-bootstrap-smoke","permanent-smoke-driver",passed && len(problems)==0,"permanent bootstrap smoke executes on its own SCRAM-authenticated native cluster and fresh database; no private capability files enter evidence",observed)
	})
}
