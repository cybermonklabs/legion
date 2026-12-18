//go:build multiprocess && databaseroles

package main

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/proof"
)

func TestCipherRoleProcessesPreserveOperations(t *testing.T) {
	// Not parallel: the external mode serializes its real native process story.
	in := roleInputsFor(t)
	selected := runtimeProperties(t, "compatible-operations", "migration-identity", "future-objects", "exact-catalog", "activation-order", "restricted-operations", "command-authority", "audit-boundary", "guard-before-listen", "authority-matrix", "catalog-matrix", "dev-launcher")
	if in.manifest.Mode != "all" || in.manifest.Compatible.Broker == "" {
		t.Fatal("processes requires the verified released-compatible-image all-mode manifest")
	}
	independent := in
	// The excess-ACL control changes applied SQL bytes. Only its future/catalog
	// story consumes those bytes; serving/compatibility use independent H.
	if in.label == "excess-table-grants" {
		independent.target = in.head
	}
	if selected["compatible-operations"] {
		roleCompatibleStory(t, independent, selected)
		roleCompatibleExpansionWindow(t, in, selected)
	}
	if selected["migration-identity"] || selected["future-objects"] || selected["exact-catalog"] {
		roleFutureStory(t, in, selected)
	}
	if selected["restricted-operations"] || selected["activation-order"] {
		roleRestrictedStory(t, independent, selected)
	}
	if selected["command-authority"] {
		roleCommandClasses(t, in)
	}
	if selected["audit-boundary"] || selected["guard-before-listen"] || selected["authority-matrix"] {
		roleAuthorityMatrix(t, in, selected)
	}
	if selected["catalog-matrix"] {
		roleCatalogMatrix(t, in)
	}
	if selected["dev-launcher"] {
		roleDevLauncher(t, in)
	}
	roleComplete(in)
}

// Every substory has its own cluster. Its prerequisites use the recorded head;
// only the step being judged uses the selected target. Thus a broken migrate
// control cannot prevent the serving, command or rollback assertions from running.
func roleCompatibleStory(t *testing.T, in roleInputs, selected map[string]bool) {
	t.Helper()
	t.Run("released-compatible-before-and-after-handover", func(t *testing.T) {
		f := newRoleFixture(t, in, true)
		f.oldLogin(t)
		f.exec(t, "ALTER DATABASE "+pgx.Identifier{f.database}.Sanitize()+" OWNER TO "+pgx.Identifier{f.old}.Sanitize()+"; ALTER SCHEMA public OWNER TO "+pgx.Identifier{f.old}.Sanitize())
		old := in.path(t, in.manifest.Compatible.Broker)
		oldHash := in.digest(t, in.manifest.Compatible.Broker)
		migration := roleMigrate(t, old, f.oldURL, "")
		if migration.Exit != 0 {
			t.Fatal("the exact compatible released image could not explicitly migrate its own schema")
		}
		roleDDLObserver(t, f)
		api := newApprovalFixture(t)
		public := newFront(t)
		process, trace := roleStart(t, in, api, old, f.oldURL, public.URL, false)
		if process.Addr == "" {
			t.Fatal("compatible released no-DDL image never served before ownership handover")
		}
		public.route(t, process)
		beforeDDL := roleDDLCount(t, f)
		first := roleDriveOperations(t, in, selected, f, api, process, public.URL, old, f.oldURL, "compatible-before")
		before := f.capture(t, in, "compatible/before-handover")
		// The real fixture is the only populated-schema ownership/grant writer.
		script := filepath.Join(in.path(t, in.target.Source), "packages/envoy/scripts/prepare-cipher-roles-fixture.sh")
		cmd := exec.CommandContext(t.Context(), "bash", script, "--admin-dsn-env", "CIPHER_ROLE_FIXTURE_ADMIN", "--inventory", in.path(t, in.target.Inventory), "--old-login", f.old, "--migrate-login", f.migration, "--serving-login", f.serving)
		cmd.Env = roleDatabaseEnvironment("CIPHER_ROLE_FIXTURE_ADMIN=" + f.adminURL)
		prepared := roleRun(t, cmd, "")
		if prepared.Exit != 0 {
			t.Fatal("the actual ownership-handover fixture failed; this is not a compatible-operation control result")
		}
		after := f.capture(t, in, "compatible/after-handover")
		second := roleDriveOperations(t, in, selected, f, api, process, public.URL, old, f.oldURL, "compatible-after")
		// No image, process, proof audience or database URL changed during the
		// ownership transaction. A cold restart also must work as restricted old.
		roleStop(t, process)
		listeners := roleListenerObservation(t, trace, true)
		coldDDLBefore := roleDDLCount(t, f)
		restart, restartTrace := roleStart(t, in, api, old, f.oldURL, public.URL, false)
		cold := false
		if restart.Addr != "" {
			public.route(t, restart)
			cold = roleDriveOperations(t, in, selected, f, api, restart, public.URL, old, f.oldURL, "compatible-cold-restart")
		}
		roleStop(t, restart)
		coldListeners := roleListenerObservation(t, restartTrace, true)
		compatibleRight := roleCommandIdentity(t, f, f.oldURL, false)
		sameURL := roleEnvironmentValue(process.Cmd.Env, "BROKER_DATABASE_URL") == f.oldURL && roleEnvironmentValue(restart.Cmd.Env, "BROKER_DATABASE_URL") == f.oldURL
		zeroBootDDL := beforeDDL == 0 && roleDDLCount(t, f) == coldDDLBefore
		sameImage := oldHash == runtimeBinaryDigest(t, old)
		in.e.judge("compatible-operations", "unchanged-image-and-url", first && second && cold && sameURL && zeroBootDDL && sameImage && compatibleRight["authenticated"] == true,
			"exact released no-DDL image and identical old-login URL keep real operations across ownership handover and cold restart",
			map[string]any{"before": first, "same_process_after": second, "restricted_cold_restart": cold, "same_image": sameImage, "same_url": sameURL, "zero_boot_ddl": zeroBootDDL, "url_identity": f.old, "fixture_exit": prepared.Exit, "image": in.manifest.Compatible.Image, "source": in.manifest.Compatible.Source, "listeners": listeners, "cold_listeners": coldListeners, "objects_before": len(before.Objects), "objects_after": len(after.Objects), "ddl_before_handover": beforeDDL})
		if selected["exact-catalog"] {
			problems := roleCatalogProblems(t, in.path(t, in.target.Inventory), after, []string{f.old, f.serving}, true)
			in.e.judge("exact-catalog", "ownership-handover", len(problems) == 0, "complete handover owner/default/raw/effective ACL and role closure equality", problems)
		}
		roleCreationArtifact(t, in, f, "compatible/fixture.json")
	})
}

// roleProtocolFailure is only a protocol assertion from the existing pod client,
// not an arbitrary panic. The process driver records a SQLSTATE/API outcome and
// continues other required scenarios. An unexpected panic still aborts the run.
type roleProtocolFailure struct{}
type rolePodReporter struct {
	t         *testing.T
	exchanges *[]map[string]any
}

func (r rolePodReporter) Helper() { r.t.Helper() }
func (r rolePodReporter) Logf(format string, args ...any) {
	if format != "> %s %s\n< %d %s" || len(args) != 4 {
		return
	}
	method, methodOK := args[0].(string)
	path, pathOK := args[1].(string)
	status, statusOK := args[2].(int)
	if methodOK && pathOK && statusOK && strings.HasPrefix(path, "/") {
		*r.exchanges = append(*r.exchanges, map[string]any{"method": method, "path": path, "status": status})
	}
}
func (r rolePodReporter) Fatalf(_ string, _ ...any) { panic(roleProtocolFailure{}) }

// roleDriveOperations records its verdict under the phase's property only where that property is
// selected; its result feeds the caller's own verdicts either way.
func roleDriveOperations(t *testing.T, in roleInputs, selected map[string]bool, f *roleFixture, api approvalFixture, process *brokerProcess, base, binary, raw, phase string) (ok bool) {
	t.Helper()
	property := auditProperty("restricted-operations")
	if strings.HasPrefix(phase, "compatible-") {
		property = "compatible-operations"
	}
	outcomes := map[string]any{"phase": phase, "login": roleURLUser(t, raw)}
	var exchanges []map[string]any
	ddlBefore := roleDDLCount(t, f)
	defer func() {
		if caught := recover(); caught != nil {
			if _, expected := caught.(roleProtocolFailure); !expected {
				panic(caught)
			}
			outcomes["protocol_failure"] = true
			outcomes["sqlstate_42501_observed"] = strings.Contains(process.Log(), "42501")
			if selected[string(property)] && (in.label != "remove-old-login-grants" || !strings.HasPrefix(phase, "compatible-") || outcomes["sqlstate_42501_observed"] != true) {
				in.e.unknown(property, phase+"-protocol", "complete real protocol assertions", "protocol failure without its declared insufficient-privilege cause; not a caught control")
			}
			ok = false
		}
		outcomes["zero_ddl"] = roleDDLCount(t, f) == ddlBefore
		ok = ok && outcomes["zero_ddl"] == true
		writes := roleWriteIdentities(t, f)
		writeIdentityOK, writeSeen := true, false
		for _, write := range writes {
			if write["session_user"] == roleURLUser(t, raw) {
				writeSeen = true
				writeIdentityOK = writeIdentityOK && write["current_user"] == write["session_user"]
			}
		}
		outcomes["write_identities"] = writes
		outcomes["intended_login_observed_writing"] = writeSeen && writeIdentityOK
		ok = ok && writeSeen && writeIdentityOK
		outcomes["api_exchanges"] = exchanges
		in.save(t, "operations/"+phase+".json", outcomes)
		if selected[string(property)] {
			in.e.judge(property, phase, ok, "real authenticated operations commit expected state and audit records, reveal only value equality, and run zero DDL", outcomes)
		}
	}()
	if process.Addr == "" {
		outcomes["startup_exit"] = process.Cmd.ProcessState.ExitCode()
		return false
	}
	health, _ := roleHTTP(t, http.MethodGet, base, "/healthz", nil, nil)
	outcomes["health_status"] = health
	if health != 200 {
		return false
	}
	pods := api.pods(t, base)
	pods.T = rolePodReporter{t: t, exchanges: &exchanges}
	launcher := pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	pod := pods.Enroll(launcher, "role-proof-"+phase, approvalPodAccount)
	request := pods.Ask(pod, approvalSecretName)
	outcomes["request_state"] = request.State
	if request.State != "pending" || request.RecordID == nil {
		return false
	}
	// The browser helper performs the real OIDC authorization-code flow and
	// decision form. It never substitutes an in-process broker handler.
	browser := ciphertest.NewBrowser(t, base, nil, api.issuer)
	browser.SignIn(t, *request.RecordID, ciphertest.Person(ada))
	page := browser.Page(t, *request.RecordID)
	form := ciphertest.DecisionForm(t, page.Body, *request.RecordID)
	if form == nil {
		outcomes["decision_form"] = false
		return false
	}
	decision := browser.FromPage(t, "/approve", ciphertest.Decision(form, "approve"))
	outcomes["decision_status"] = decision.Status
	if decision.Status != 303 || strings.Contains(decision.Header.Get("Location"), "refused=") {
		return false
	}
	granted := pods.State(pod, request.RequestID)
	outcomes["committed_request_state"] = granted.State
	if granted.State != "granted" || granted.GrantID == nil {
		return false
	}
	values := pods.Values(pod, *granted.GrantID)
	outcomes["released_value_equals_expected"] = values[approvalSecretName] == approvalSecretValue
	if outcomes["released_value_equals_expected"] != true {
		return false
	}
	var leaseBefore time.Time
	if err := f.admin.QueryRow(t.Context(), `select lease_expires_at from public.enrollments where id=$1`, pod.EnrollmentID).Scan(&leaseBefore); err != nil {
		t.Fatal(err)
	}
	renewPath := "/v1/enrollments/" + pod.EnrollmentID + "/renew"
	signed, err := proof.Sign(pod.Key, pod.EnrollmentID, http.MethodPost, base+renewPath, time.Now())
	if err != nil {
		t.Fatal("sign enrollment renewal")
	}
	token := pods.Token(approvalPodAccount, pod.RuntimeID)
	body, err := json.Marshal(map[string]string{"pod_token": token})
	if err != nil {
		t.Fatal(err)
	}
	renewStatus, _ := roleHTTP(t, http.MethodPost, base, renewPath, map[string]string{"Proof": signed}, strings.NewReader(string(body)))
	outcomes["renew_status"] = renewStatus
	var renewed bool
	if err := f.admin.QueryRow(t.Context(), `select lease_expires_at >= $2 and pod_token_renewed_at is not null from public.enrollments where id=$1`, pod.EnrollmentID, leaseBefore).Scan(&renewed); err != nil {
		t.Fatal(err)
	}
	outcomes["renewal_committed"] = renewed
	if renewStatus != 200 || !renewed {
		return false
	}
	// end-sessions acts on the browser session the real sign-in just committed.
	var sessionsBefore int
	if err := f.admin.QueryRow(t.Context(), `select count(*) from public.browser_sessions where login=$1`, ada).Scan(&sessionsBefore); err != nil {
		t.Fatal(err)
	}
	end := roleOperator(t, binary, raw, endSessionsCommand, ada)
	var sessionsAfter int
	if err := f.admin.QueryRow(t.Context(), `select count(*) from public.browser_sessions where login=$1`, ada).Scan(&sessionsAfter); err != nil {
		t.Fatal(err)
	}
	outcomes["end_sessions_exit"], outcomes["browser_sessions_removed"] = end.Exit, sessionsBefore > 0 && sessionsAfter == 0
	outcomes["end_sessions_command"] = end
	if !roleOperatorSucceeded(end) || sessionsBefore == 0 || sessionsAfter != 0 {
		return false
	}
	revokeBody, _ := json.Marshal(map[string]string{"approver": carol})
	revoked, answer := roleHTTP(t, http.MethodPost, base, "/v1/launcher-credentials/"+launcher.CredentialID+"/revoke-by-approver", map[string]string{"Authorization": "Bearer " + api.dispatchToken(t)}, strings.NewReader(string(revokeBody)))
	outcomes["revoke_status"] = revoked
	var state string
	_ = json.Unmarshal(answer["state"], &state)
	outcomes["revoke_state"] = state
	if revoked != 200 || state != "revoked" {
		return false
	}
	signed, err = proof.Sign(pod.Key, pod.EnrollmentID, http.MethodPost, base+renewPath, time.Now())
	if err != nil {
		t.Fatal("sign revoked enrollment probe")
	}
	refused, refusal := roleHTTP(t, http.MethodPost, base, renewPath, map[string]string{"Proof": signed}, strings.NewReader(string(body)))
	var code string
	_ = json.Unmarshal(refusal["code"], &code)
	outcomes["renew_after_revoke_status"], outcomes["renew_after_revoke_code"] = refused, code
	if refused != 401 || code != "ENROLLMENT_NOT_LIVE" {
		return false
	}
	var committed bool
	if err := f.admin.QueryRow(t.Context(), `select c.revoked_at is not null and e.revoked_at is not null and g.revoked_at is not null from public.enrollments e join public.launcher_credentials c on c.id=e.launcher_credential_id join public.grants g on g.enrollment_id=e.id where e.id=$1 and g.id=$2`, pod.EnrollmentID, *granted.GrantID).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	outcomes["revocation_committed"] = committed
	audits := map[string]int{}
	for _, kind := range []string{"request.created", "request.granted", "grant.used", "enrollment.created", "enrollment.revoked"} {
		var count int
		if err := f.admin.QueryRow(t.Context(), `select count(*) from public.audit where kind=$1 and enrollment_id=$2`, kind, pod.EnrollmentID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		audits[kind] = count
	}
	var credentialAudit int
	if err := f.admin.QueryRow(t.Context(), `select count(*) from public.audit where kind='launcher_credential.revoked' and detail->>'credential_id'=$1`, launcher.CredentialID).Scan(&credentialAudit); err != nil {
		t.Fatal(err)
	}
	audits["launcher_credential.revoked"] = credentialAudit
	outcomes["audit_rows"] = audits
	for _, count := range audits {
		if count < 1 {
			return false
		}
	}
	operators := roleRevokeDispatchRows(t, in, binary, raw, f, phase)
	outcomes["revoke_dispatch_signins"] = operators
	return committed && operators
}

func roleOperator(t *testing.T, binary, raw string, args ...string) roleCommandResult {
	t.Helper()
	traced, trace := roleTracedBinary(t, binary)
	cmd := exec.CommandContext(t.Context(), traced, args...)
	environment := roleDatabaseEnvironment
	if len(args) > 0 && args[0] == endSessionsCommand {
		environment = roleEnvironment
	}
	cmd.Env = environment("BROKER_DATABASE_URL="+raw, "BROKER_SIGNIN=off", "BROKER_PUBLIC_URL=http://127.0.0.1:9", "BROKER_SECRETS_STORE=memory", "BROKER_SECRETS_PREFIX="+testSecretsPrefix, "BROKER_MEMORY_SECRETS_FILE="+emptyMemoryFile(t))
	result := roleRun(t, cmd, "")
	listeners := roleListenerObservation(t, trace, true)
	result.Listeners = &listeners
	return result
}

func roleRevokeDispatchRows(t *testing.T, in roleInputs, binary, raw string, f *roleFixture, phase string) bool {
	t.Helper()
	var commands []roleCommandResult
	defer func() { in.save(t, "commands/revoke-dispatch-"+phase+".json", commands) }()
	seed := seedDispatchSignIns
	for _, suffix := range []string{"11", "12", "13", "14"} {
		seed = strings.ReplaceAll(seed, "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d"+suffix, uuid.NewString())
	}
	for _, name := range []string{"rec-sign-in-person", "rec-sign-in-none", "rec-sign-in-old", "rec-machine", "thumbprint-sign-in-person", "thumbprint-sign-in-none", "thumbprint-sign-in-old", "thumbprint-machine"} {
		seed = strings.ReplaceAll(seed, name, name+"-"+phase)
	}
	seed = strings.ReplaceAll(seed, "from launcher_credentials c;", "from launcher_credentials c where c.key_thumbprint like '%-"+phase+"';")
	f.exec(t, seed)
	var auditBefore int
	if err := f.admin.QueryRow(t.Context(), `select count(*) from public.audit where kind='launcher_credential.revoked' and actor=$1`, enroll.DispatchSignInsActor).Scan(&auditBefore); err != nil {
		t.Fatal(err)
	}
	result := roleOperator(t, binary, raw, revokeDispatchSignInsCommand)
	commands = append(commands, result)
	if !roleOperatorSucceeded(result) || !strings.Contains(result.text, "revoked 3 Dispatch sign-ins") {
		return false
	}
	for _, name := range []string{"person", "none", "old", "machine"} {
		var revoked, access, refresh bool
		thumbprint := "thumbprint-sign-in-" + name + "-" + phase
		if name == "machine" {
			thumbprint = "thumbprint-machine-" + phase
		}
		if err := f.admin.QueryRow(t.Context(), `select c.revoked_at is not null,a.active,r.active from public.launcher_credentials c join public.oauth_access_tokens a on a.credential_id=c.id join public.oauth_refresh_tokens r on r.credential_id=c.id where c.key_thumbprint=$1`, thumbprint).Scan(&revoked, &access, &refresh); err != nil {
			t.Fatal(err)
		}
		want := name != "machine"
		if revoked != want || access == want || refresh == want {
			return false
		}
	}
	var after int
	if err := f.admin.QueryRow(t.Context(), `select count(*) from public.audit where kind='launcher_credential.revoked' and actor=$1`, enroll.DispatchSignInsActor).Scan(&after); err != nil {
		t.Fatal(err)
	}
	repeat := roleOperator(t, binary, raw, revokeDispatchSignInsCommand)
	commands = append(commands, repeat)
	return after-auditBefore == 3 && roleOperatorSucceeded(repeat) && strings.Contains(repeat.text, "revoked 0 Dispatch sign-ins")
}

func roleRestrictedStory(t *testing.T, in roleInputs, selected map[string]bool) {
	t.Helper()
	t.Run("coordinated-serving-switch-and-rollback", func(t *testing.T) {
		f := newRoleFixture(t, in, true)
		roleRequireHeadMigration(t, in, f)
		f.oldLogin(t)
		f.exec(t, "GRANT cipher_serving TO "+pgx.Identifier{f.old}.Sanitize()+" WITH INHERIT TRUE,SET TRUE,ADMIN FALSE")
		roleDDLObserver(t, f)
		api := newApprovalFixture(t)
		public := newFront(t)
		old := in.path(t, in.manifest.Compatible.Broker)
		prior, priorTrace := roleStart(t, in, api, old, f.oldURL, public.URL, false)
		if prior.Addr == "" {
			t.Fatal("restricted compatible rollback path did not start on head schema")
		}
		public.route(t, prior)
		// A failed rights migration must not mutate the desired image/login pair.
		activeImage, activeLogin := in.manifest.Compatible.Image, f.old
		f.exec(t, "ALTER TABLE public.audit OWNER TO "+pgx.Identifier{f.old}.Sanitize())
		before := f.capture(t, in, "activation/refused-before")
		failed := roleMigrate(t, in.path(t, in.target.Broker), f.migrationURL, "public.audit")
		if failed.Exit == 0 {
			activeImage, activeLogin = in.manifest.Head, f.serving
		}
		after := f.capture(t, in, "activation/refused-after")
		status, _ := roleHTTP(t, http.MethodGet, public.URL, "/healthz", nil, nil)
		oldAfterFailure := roleDriveOperations(t, in, selected, f, api, prior, public.URL, old, f.oldURL, "compatible-after-failed-bootstrap-migrate")
		if selected["activation-order"] {
			in.e.judge("activation-order", "failed-migration-no-switch", failed.Exit != 0 && failed.BootstrapPrefix && activeImage == in.manifest.Compatible.Image && activeLogin == f.old && status == 200 && oldAfterFailure && roleSameCatalog(before, after), "failed rights migration leaves image/login and catalogs unchanged; the old process still commits complete audit-producing operations", map[string]any{"migration": failed, "active_image": activeImage, "active_login": activeLogin, "old_health_status": status, "old_committed_operations_after_refusal": oldAfterFailure, "catalog_unchanged": roleSameCatalog(before, after)})
		}
		f.exec(t, "ALTER TABLE public.audit OWNER TO cipher_migrate")
		applied := roleMigrate(t, roleSetupBroker(t, in), f.migrationURL, "")
		if applied.Exit != 0 {
			t.Fatal("activation precondition did not restore its recorded migration state")
		}
		terminalBefore := f.capture(t, in, "activation/terminal-before")
		terminal := roleMigrate(t, in.path(t, in.head.Census["terminal"].Broker), f.migrationURL, "role_proof_required")
		terminalAfter := f.capture(t, in, "activation/terminal-after")
		oldAfterTerminal := roleDriveOperations(t, in, selected, f, api, prior, public.URL, old, f.oldURL, "compatible-after-terminal-validation-refusal")
		if selected["activation-order"] {
			in.e.judge("activation-order", "terminal-validation-no-switch", terminal.Exit != 0 && terminal.NamedDiagnostic && activeImage == in.manifest.Compatible.Image && activeLogin == f.old && oldAfterTerminal && roleOnlyIndexResidue(terminalBefore, terminalAfter, "public.role_proof_window_index"), "terminal expected-set failure selects no new image/login; only the allowed index remains and the same restricted compatible process still commits audit-producing operations", map[string]any{"command": terminal, "unchanged_image": activeImage == in.manifest.Compatible.Image, "unchanged_login": activeLogin == f.old, "old_committed_operations_after_terminal_refusal": oldAfterTerminal, "allowed_residue": "public.role_proof_window_index"})
		}
		indexRetry := roleMigrate(t, in.path(t, in.head.Census["window"].Broker), f.migrationURL, "")
		if indexRetry.Exit != 0 {
			t.Fatal("safe same-index retry did not restore the serving-switch precondition")
		}
		roleStop(t, prior)
		roleListenerObservation(t, priorTrace, true)
		candidateDDLBefore := roleDDLCount(t, f)
		candidate, candidateTrace := roleStart(t, in, api, in.path(t, in.target.Broker), f.servingURL, public.URL, true)
		if candidate.Addr != "" {
			activeImage, activeLogin = in.manifest.Head, f.serving
			public.route(t, candidate)
		}
		operated := false
		if candidate.Addr != "" {
			operated = roleDriveOperations(t, in, selected, f, api, candidate, public.URL, in.path(t, in.target.Broker), f.servingURL, "restricted-candidate")
		}
		operated = operated && roleDDLCount(t, f) == candidateDDLBefore
		if selected["restricted-operations"] && candidate.Addr == "" {
			in.e.judge("restricted-operations", "candidate-positive-start", false, "safe candidate really listens and serves healthy/authenticated routes", map[string]any{"exit": candidate.Cmd.ProcessState.ExitCode()})
		}
		roleStop(t, candidate)
		listeners := roleListenerObservation(t, candidateTrace, true)
		if selected["restricted-operations"] {
			in.e.judge("restricted-operations", "all-listener-positive", operated && listeners.SuccessfulBinds >= 4 && listeners.ListenCalls >= 4, "safe candidate serves API, metrics, airlock and edge listeners, plus real authenticated routes", listeners)
		}
		rollbackDDLBefore := roleDDLCount(t, f)
		rollback, rollbackTrace := roleStart(t, in, api, old, f.oldURL, public.URL, false)
		rollbackOK := false
		if rollback.Addr != "" {
			public.route(t, rollback)
			rollbackOK = roleDriveOperations(t, in, selected, f, api, rollback, public.URL, old, f.oldURL, "restricted-rollback")
		}
		rollbackOK = rollbackOK && roleDDLCount(t, f) == rollbackDDLBefore
		roleStop(t, rollback)
		roleListenerObservation(t, rollbackTrace, true)
		if selected["activation-order"] {
			in.e.judge("activation-order", "simultaneous-switch-and-restricted-rollback", applied.Exit == 0 && activeImage == in.manifest.Head && activeLogin == f.serving && operated && rollbackOK, "successful migrate precedes one image/login-pair switch; compatible image and restricted old login remain usable", map[string]any{"migrate_exit": applied.Exit, "candidate_image": activeImage, "candidate_login": activeLogin, "candidate_operations": operated, "restricted_rollback_operations": rollbackOK, "rollback_image": in.manifest.Compatible.Image, "rollback_login": f.old})
		}
		roleCreationArtifact(t, in, f, "activation/fixture.json")
	})
}
