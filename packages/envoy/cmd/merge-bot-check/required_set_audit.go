package main

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
)

type requiredSetAudit struct {
	root                evidence
	target              requiredSetTarget
	repo, profileName   string
	profile             requiredSetProfile
	now, before, branch map[string][]evidence
	protectionError     error
}

func bindRequiredSet(root evidence) (a requiredSetAudit, err error) {
	if unread := evidenceDecision(func() { err = a.bind(root) }); unread != nil {
		err = unread
	}
	return a, err
}

func (a *requiredSetAudit) bind(root evidence) error {
	a.root = root
	a.repo = root.field("repo").text()
	if !repoName.MatchString(a.repo) {
		return fmt.Errorf("recording repo must name owner/repository, got %q", a.repo)
	}
	a.profileName = root.field("profile").require(evidenceText, "recording is missing profile").(string)
	var known bool
	a.profile, known = requiredSetProfiles[a.profileName]
	if !known {
		return fmt.Errorf("the record names the profile %q, not one of %s", a.profileName, requiredSetProfileNames())
	}
	t := root.field("target")
	a.target = requiredSetTarget{
		RulesetID: t.field("ruleset_id").positive(), Branch: t.field("branch").text(),
		Workflow: t.field("workflow").text(), CIAppID: t.field("ci_app_id").positive(), MergeBotAppID: t.field("merge_bot_app_id").positive(),
	}
	if err := a.target.checkInputs(); err != nil {
		return err
	}
	now, before, branch := root.field("ruleset"), root.field("before"), root.field("main_rules")
	a.now = indexAuditRules(now.field("rules").items(false, "ruleset enumerated no rules"))
	if before.missing() || before.null() {
		return fmt.Errorf("the record holds no --before record of ruleset %d", a.target.RulesetID)
	}
	for _, snapshot := range []evidence{now, before} {
		id := snapshot.field("id").positive()
		if id != a.target.RulesetID {
			source := "the record"
			if snapshot.path == "before" {
				source = "the --before record"
			}
			return fmt.Errorf("%s.id: %s holds ruleset %d, not %d (target.ruleset_id)", snapshot.path, source, id, a.target.RulesetID)
		}
		if kind := snapshot.field("target").text(); kind != "branch" {
			return fmt.Errorf("%s.target is %q, but the audit requires a branch ruleset", snapshot.path, kind)
		}
	}
	a.before = indexAuditRules(before.field("rules").items(false, fmt.Sprintf("the --before record of ruleset %d enumerated no rules", a.target.RulesetID)))
	if branch.missing() || branch.null() {
		return fmt.Errorf("main_rules: the record holds no rules for %s", a.target.Branch)
	}
	applied := branch.items(false, "no rules were read for "+a.target.Branch)
	if err := a.bindSources(now, before, applied); err != nil {
		return err
	}
	a.branch = indexAuditRules(applied)
	for _, field := range []string{"main_rules_scope", "main_protection_scope"} {
		scope := root.field(field)
		if repo := scope.field("repo").text(); !strings.EqualFold(repo, a.repo) {
			return fmt.Errorf("%s.repo %q differs from recorded repo %q", field, repo, a.repo)
		}
		if branch := scope.field("branch").text(); branch != a.target.Branch {
			return fmt.Errorf("%s.branch %q differs from target.branch %q", field, branch, a.target.Branch)
		}
	}
	workflow := a.root.field("ci_workflow")
	text := workflow.field("text").require(evidenceText, "the record holds no text for "+a.target.Workflow).(string)
	path, ref, sha := workflow.field("path").text(), workflow.field("ref").text(), workflow.field("sha").text()
	if repo := workflow.field("repo").text(); !strings.EqualFold(repo, a.repo) {
		return fmt.Errorf("ci_workflow.repo %q differs from recorded repo %q", repo, a.repo)
	}
	if path != a.target.Workflow || ref != a.target.Branch {
		return fmt.Errorf("ci_workflow.path and ci_workflow.ref: the record holds %s at %s, not %s at %s", path, ref, a.target.Workflow, a.target.Branch)
	}
	if blob := gitBlobSHA(text); blob != sha {
		return fmt.Errorf("ci_workflow.sha: recorded %s at %s whose git blob hash is %s, not its sha %s", path, ref, blob, sha)
	}
	return nil
}

func (a requiredSetAudit) bindSources(now, before evidence, branch []evidence) error {
	readSource := func(row evidence, prefix string) (rulesetSource, error) {
		kind, source := row.field(prefix+"source_type"), row.field(prefix+"source")
		origin := rulesetSource{kind.text(), source.text()}
		return origin, origin.check(a.repo, kind.path, source.path)
	}
	current, err := readSource(now, "")
	if err != nil {
		return err
	}
	old, err := readSource(before, "")
	if err != nil {
		return err
	}
	if !old.matches(current) {
		return fmt.Errorf("before.source_type and before.source name %s %q while ruleset.source_type and ruleset.source name %s %q for ruleset %d",
			old.kind, old.name, current.kind, current.name, a.target.RulesetID)
	}
	corroborated, hasOrganization := current.kind == "Repository", current.kind == "Organization"
	sources := map[int64]rulesetSource{a.target.RulesetID: current}
	for _, rule := range branch {
		id := rule.field("ruleset_id").positive()
		source, err := readSource(rule, "ruleset_")
		if err != nil {
			return err
		}
		if seen, ok := sources[id]; ok && !source.matches(seen) {
			return fmt.Errorf("%s.ruleset_source_type and %s.ruleset_source name %s %q while another observation names %s %q for ruleset %d",
				rule.path, rule.path, source.kind, source.name, seen.kind, seen.name, id)
		}
		sources[id] = source
		corroborated = corroborated || source.kind == "Repository"
		hasOrganization = hasOrganization || source.kind == "Organization"
	}
	if corroborated {
		return nil
	}
	if hasOrganization {
		owner, _, _ := strings.Cut(a.repo, "/")
		return fmt.Errorf("Organization ruleset sources corroborate repository owner %q but cannot corroborate repo %q", owner, a.repo)
	}
	return fmt.Errorf("Enterprise ruleset sources do not corroborate repo %q", a.repo)
}

func indexAuditRules(rows []evidence) map[string][]evidence {
	byType := make(map[string][]evidence)
	for _, row := range rows {
		kind := row.field("type").text()
		byType[kind] = append(byType[kind], row)
	}
	return byType
}

func (a requiredSetAudit) check() result {
	var out result
	target := a.target
	out.summary = append(out.summary, fmt.Sprintf("ruleset: %d on %s (%s)", target.RulesetID, target.Branch, a.repo),
		"profile: "+a.profileName, "workflow: "+target.Workflow)
	checks, checksRead := readAuditChecks(&out, a.now["required_status_checks"])
	if checksRead && len(checks) > 0 {
		names := make([]string, 0, len(checks))
		for _, check := range checks {
			names = append(names, check.Context)
		}
		out.summary = append(out.summary, "required checks: "+strings.Join(names, ", "))
	} else {
		out.summary = append(out.summary, "required checks: unread")
		if checksRead {
			out.unread("ruleset enumerated no required checks")
		}
	}
	if !out.judged(func() {
		if a.protectionError != nil {
			out.unread("%v", a.protectionError)
			return
		}
		judgeEvidence(&out, func() {
			if readError := a.root.field("main_protection_read_error").optionalText(); readError != "" {
				out.unread("%s", readError)
				return
			}
			a.checkProtection(&out)
		})
	}) {
		out.summary = append(out.summary, "classic branch protection: unread")
	}
	judgeEvidence(&out, func() {
		at := a.root.field("ruleset").field("enforcement")
		enforcement := at.require(evidenceText, fmt.Sprintf("ruleset %d records no enforcement", target.RulesetID)).(string)
		if enforcement != "active" {
			out.fail("ruleset %d enforcement is %s, not active, so GitHub requires none of its checks", target.RulesetID, enforcement)
		}
	})
	beforeChecks, beforeRead := readAuditChecks(&out, a.before["required_status_checks"])
	applied := a.checkBranchRules(&out)
	branchChecks, branchRead := readAuditChecks(&out, applied["required_status_checks"])
	var dispatchApp int64
	var currentVerification, branchVerification bool
	checkSetsRead := judgeEvidence(&out, func() {
		app := a.root.field("dispatch_app_id")
		switch {
		case !app.missing():
			dispatchApp = app.integer()
			if dispatchApp <= 0 {
				app.unread(fmt.Sprintf("the record's dispatch_app_id %d is not an App id", dispatchApp))
			}
		case requiresAuditVerification(checks) || requiresAuditVerification(beforeChecks) || requiresAuditVerification(branchChecks):
			app.unread("recording is missing dispatch_app_id (DISPATCH_APP_ID for " + checknames.DispatchVerificationCheck + ")")
		}
		appText := "unset"
		if dispatchApp > 0 {
			appText = strconv.FormatInt(dispatchApp, 10)
		}
		out.summary = append(out.summary, fmt.Sprintf("expected Apps: --ci-app-id=%d --merge-bot-app-id=%d DISPATCH_APP_ID=%s", target.CIAppID, target.MergeBotAppID, appText))
		after := target.wants(a.profile.to, dispatchApp)
		if checksRead {
			currentVerification = checkCutoverSet(&out, "ruleset", checks, after, dispatchApp)
		}
		if branchRead {
			branchVerification = checkCutoverSet(&out, target.Branch, branchChecks, after, dispatchApp)
		}
		if beforeRead {
			a.checkBeforeChecks(&out, beforeChecks, checks, checksRead, dispatchApp)
		}
	})
	a.checkSettings(&out, currentVerification && branchVerification, checkSetsRead && checksRead && branchRead)
	a.checkSnapshots(&out)
	a.checkWorkflow(&out)
	if (!checksRead || !beforeRead || !branchRead) && len(out.failures) == 0 {
		out.summary = nil
	}
	return out
}

func readAuditChecks(out *result, rules []evidence) ([]requiredCheck, bool) {
	var checks []requiredCheck
	allRead := true
	for _, rule := range rules {
		ok := judgeEvidence(out, func() {
			params := rule.field("parameters")
			if params.missing() || params.null() {
				panic(unreadEvidence(params.path + ".required_status_checks: is missing"))
			}
			for _, row := range params.field("required_status_checks").items(false, "enumerated no checks") {
				checks = append(checks, requiredCheck{row.field("context").text(), row.field("integration_id").optionalInteger()})
			}
		})
		allRead = allRead && ok
	}
	return checks, allRead
}

func requiresAuditVerification(checks []requiredCheck) bool {
	return slices.ContainsFunc(checks, func(check requiredCheck) bool { return check.Context == checknames.DispatchVerificationCheck })
}

func (a requiredSetAudit) checkBeforeChecks(out *result, recorded, current []requiredCheck, currentRead bool, dispatchApp int64) {
	if len(recorded) == 0 {
		out.unread("the --before record enumerated no required checks")
		return
	}
	checkCutoverSet(out, "the --before record", recorded, a.target.wants(a.profile.from, dispatchApp), dispatchApp)
	if !currentRead {
		return
	}
	expected := slices.Clone(recorded)
	if !a.profile.unwritten {
		expected = slices.DeleteFunc(expected, func(check requiredCheck) bool { return check.Context == a.profile.from })
		expected = append(expected, a.target.wantCheck(a.profile.to))
	}
	if checkList(current) != checkList(expected) {
		out.fail("ruleset %d requires %s; from the --before record's %s, the profile %s allows exactly %s", a.target.RulesetID, checkList(current), checkList(recorded), a.profileName, checkList(expected))
	}
}

func (a requiredSetAudit) checkSettings(out *result, verification, verificationRead bool) {
	id, branch := a.target.RulesetID, a.target.Branch
	if len(a.now["merge_queue"]) > 0 {
		out.fail("ruleset %d has a merge_queue rule, so GitHub's merge queue, not the merge bot, merges into %s", id, branch)
	}
	for _, row := range a.now["required_status_checks"] {
		judgeEvidence(out, func() {
			if row.field("parameters").field("strict_required_status_checks_policy").boolean() {
				out.fail("ruleset %d's strict_required_status_checks_policy is true, so GitHub refuses a pull request whose branch is behind %s", id, branch)
			}
		})
	}
	if len(a.now["required_linear_history"]) == 0 {
		out.fail("ruleset %d has no required_linear_history rule", id)
	}
	if len(a.now["deletion"]) == 0 {
		out.fail("ruleset %d has no deletion rule, so %s can be deleted", id, branch)
	}
	if len(a.now["non_fast_forward"]) == 0 {
		out.fail("ruleset %d has no non_fast_forward rule, so %s can be force-pushed", id, branch)
	}
	pullRequests := a.now["pull_request"]
	if len(pullRequests) == 0 {
		out.fail("ruleset %d has no pull_request rule, so it allows every merge method, not squash alone", id)
	}
	for _, rule := range pullRequests {
		params := rule.field("parameters")
		judgeEvidence(out, func() {
			if !params.field("require_code_owner_review").boolean() {
				out.fail("ruleset %d's pull_request rule requires require_code_owner_review to be true", id)
			}
		})
		judgeEvidence(out, func() {
			if params.field("require_last_push_approval").boolean() {
				out.fail("ruleset %d's pull_request rule requires an approval of the last push, which the cutover keeps off", id)
			}
		})
		judgeEvidence(out, func() {
			for _, method := range params.field("allowed_merge_methods").textList(false, "enumerated no merge methods") {
				if method != "squash" {
					out.fail("ruleset %d allows merge method %s, not squash alone", id, method)
				}
			}
		})
		judgeEvidence(out, func() {
			reviews := params.field("required_approving_review_count").integer()
			switch {
			case reviews < 0 || reviews > 1:
				out.fail("ruleset %d's pull_request rule requires %d approving reviews; the cutover allows only 0 or 1", id, reviews)
			case reviews == 0 && verificationRead && !verification:
				out.fail("ruleset %d's pull_request rule requires %d approving reviews while the Dispatch check is not required from its own App on %s", id, reviews, branch)
			}
		})
	}
}

func (a requiredSetAudit) checkBranchRules(out *result) map[string][]evidence {
	ids := make(map[int64]struct{})
	applied := make(map[string][]evidence)
	branch, selected := a.target.Branch, a.target.RulesetID
	for _, kind := range slices.Sorted(maps.Keys(a.branch)) {
		for _, rule := range a.branch[kind] {
			id := rule.field("ruleset_id").positive()
			ids[id] = struct{}{}
			switch kind {
			case "merge_queue":
				out.fail("%s has a merge_queue rule from ruleset %d, so GitHub's merge queue, not the merge bot, merges into %s", branch, id, branch)
			case "workflows":
				out.fail("%s has a workflows rule from ruleset %d, which requires workflow runs outside the cutover's required checks", branch, id)
			}
			if id != selected {
				out.fail("%s has a %s rule from ruleset %d, not only rules from ruleset %d", branch, kind, id, selected)
				continue
			}
			applied[kind] = append(applied[kind], rule)
		}
	}
	if len(ids) > 1 {
		out.fail("%s has rules from multiple rulesets %v; the audit expects only ruleset %d", branch, slices.Sorted(maps.Keys(ids)), selected)
	}
	for _, kind := range unionKeys(applied, a.now) {
		if len(applied[kind]) != len(a.now[kind]) {
			out.fail("%s holds %d %s rules from ruleset %d, and the ruleset has %d, so GitHub does not apply the ruleset to %s as recorded", branch, len(applied[kind]), kind, selected, len(a.now[kind]), branch)
			continue
		}
		for i := range applied[kind] {
			compareAuditParameters(out, kind, applied[kind][i].field("parameters"), a.now[kind][i].field("parameters"), true, func(key string, onBranch, inRuleset any) {
				out.fail("%s's %s rule from ruleset %d has %s %s, and the ruleset has %s", branch, kind, selected, key, jsonValue(onBranch), jsonValue(inRuleset))
			})
		}
	}
	return applied
}

func (a requiredSetAudit) checkSnapshots(out *result) {
	target, profile, change := a.target, a.profileName, intendedChange(a.profile)
	now, before := a.root.field("ruleset"), a.root.field("before")
	for _, field := range []string{"name", "enforcement"} {
		judgeEvidence(out, func() {
			current, old := now.field(field).text(), before.field(field).text()
			if current != old {
				out.fail("ruleset %d has %s %q, and the --before record has %q; the profile %s changes %s", target.RulesetID, field, current, old, profile, change)
			}
		})
	}
	judgeEvidence(out, func() {
		left, right := now.field("conditions"), before.field("conditions")
		if right.missing() && !left.missing() {
			right.unread("the --before record holds no conditions for comparison")
		}
		var comparison evidenceComparison
		comparison.compare(branchConditions, "conditions", left, right)
		for _, path := range comparison.unread {
			out.unread("ruleset %d's conditions are unread: %s was not read", target.RulesetID, path)
		}
		if comparison.different {
			out.fail("ruleset %d has conditions %s, and the --before record has %s; the profile %s changes %s", target.RulesetID, left.display(), right.display(), profile, change)
		}
	})
	var currentActors, oldActors []bypassActor
	currentRead := judgeEvidence(out, func() {
		currentActors = readAuditActors(now.field("bypass_actors"))
		checkBypassActors(out, ruleset{BypassActors: currentActors})
	})
	oldRead := judgeEvidence(out, func() { oldActors = readAuditActors(before.field("bypass_actors")) })
	if currentRead && oldRead && bypassList(currentActors) != bypassList(oldActors) {
		out.fail("ruleset %d's bypass_actors are %s, and the --before record's are %s; the profile %s changes %s", target.RulesetID, bypassList(currentActors), bypassList(oldActors), profile, change)
	}
	for _, kind := range unionKeys(a.now, a.before) {
		if len(a.now[kind]) != len(a.before[kind]) {
			out.fail("ruleset %d has %d %s rules, and the --before record has %d", target.RulesetID, len(a.now[kind]), kind, len(a.before[kind]))
			continue
		}
		for i := range a.now[kind] {
			compareAuditParameters(out, kind, a.now[kind][i].field("parameters"), a.before[kind][i].field("parameters"), false, func(key string, got, old any) {
				out.fail("ruleset %d's %s rule has %s %s, and the --before record has %s; the profile %s changes %s", target.RulesetID, kind, key, jsonValue(got), jsonValue(old), profile, change)
			})
		}
	}
	if a.profile.unwritten {
		judgeEvidence(out, func() {
			readTime := func(snapshot evidence) time.Time {
				at := snapshot.field("updated_at")
				at.require(evidenceText, "updated_at is unread, so a write after the record cannot be ruled out")
				return at.timestamp()
			}
			current, old := readTime(now), readTime(before)
			if current.After(old) {
				out.fail("ruleset %d was written at %s, after the --before record's %s, so it is not the ruleset of a rollback that wrote nothing", target.RulesetID, current.Format(time.RFC3339), old.Format(time.RFC3339))
			}
		})
		judgeEvidence(out, func() {
			readTime := func(key string) time.Time {
				at := a.root.field(key)
				at.require(evidenceText, "recording is missing "+key)
				return at.timestamp()
			}
			taken, started := readTime("before_taken"), readTime("rollback_started")
			out.summary = append(out.summary, fmt.Sprintf("--before-taken=%s --rollback-started=%s", taken.Format(time.RFC3339Nano), started.Format(time.RFC3339Nano)))
			if taken.After(started) {
				out.fail("the --before record was taken at %s, after the rollback started at %s, so it is not the record of the cutover's start", taken.Format(time.RFC3339), started.Format(time.RFC3339))
			}
		})
	}
}

func readAuditActors(list evidence) []bypassActor {
	var actors []bypassActor
	for _, row := range list.items(false, "no bypass actor was read from "+list.path) {
		actors = append(actors, bypassActor{row.field("actor_id").optionalInteger(), row.field("actor_type").text(), row.field("bypass_mode").text()})
	}
	return actors
}

func (a requiredSetAudit) checkProtection(out *result) {
	response := a.root.field("main_protection")
	if response.missing() || response.null() {
		response.unread("the record holds no classic branch protection for " + a.target.Branch)
	}
	status := response.field("http_status").integer()
	message := response.field("message").optionalText()
	enabled := response.field("enabled")
	checks := response.field("required_status_checks")
	switch {
	case status == http.StatusNotFound && message == "Branch not protected":
		switch {
		case !checks.missing() && !checks.null():
			out.unread(`HTTP 404 "Branch not protected" conflicts with main_protection.required_status_checks`)
		case !enabled.missing() && enabled.boolean():
			out.unread(`HTTP 404 "Branch not protected" conflicts with main_protection.enabled`)
		default:
			out.summary = append(out.summary, `classic branch protection: HTTP 404 "Branch not protected"`)
		}
		return
	case status != http.StatusOK:
		out.unread("%s's classic branch protection is unreadable: HTTP %d %q", a.target.Branch, status, message)
		return
	case message != "":
		response.field("message").unread(fmt.Sprintf("HTTP 200 contains a GitHub error message %q", message))
		return
	case !enabled.missing() && !enabled.boolean():
		out.summary = append(out.summary, "classic branch protection: HTTP 200 with enabled=false")
		return
	case checks.null():
		out.summary = append(out.summary, "classic branch protection: HTTP 200 with no required_status_checks object")
		return
	}
	checks.require(objectValue, "recording is missing main_protection.required_status_checks from the HTTP 200 response")
	contexts, entries := checks.field("contexts"), checks.field("checks")
	if contexts.missing() && entries.missing() {
		contexts.unread("no required status check was read from the branch protection response")
	}
	names := contexts.textList(true, "is missing or is not a list")
	for _, entry := range entries.items(true, "is missing or is not a list") {
		names = append(names, entry.field("context").text())
	}
	if len(names) == 0 {
		checks.unread("no required status check was read from the branch protection response")
	}
	slices.Sort(names)
	out.fail("%s's classic branch protection requires status checks %s, beside ruleset %d", a.target.Branch, strings.Join(slices.Compact(names), ", "), a.target.RulesetID)
}

func (a requiredSetAudit) checkWorkflow(out *result) {
	workflow := a.root.field("ci_workflow")
	top, err := readWorkflow(workflow.field("text").text())
	if err != nil {
		out.unread("%s: %v", a.target.Workflow, err)
		return
	}
	judgeEvidence(out, func() {
		top.require(objectValue, "not a YAML mapping")
		triggers, config := workflowTriggers(top)
		jobs := top.field("jobs")
		if err := evidenceDecision(func() {
			if jobs.missing() || len(jobs.keys()) == 0 {
				jobs.unread("the workflow enumerated no jobs")
			}
		}); err != nil {
			out.unread("%s: its jobs: %v", a.target.Workflow, err)
			return
		}
		out.summary = append(out.summary, fmt.Sprintf("%s at %s (blob %s) triggers: %s", a.target.Workflow, workflow.field("ref").text(), workflow.field("sha").text(), strings.Join(triggers, ", ")))
		a.target.checkPullRequestWorkflow(out, top, triggers, config, a.profileName, a.profile.trigger)
	})
}

func (e evidence) positive() int64 {
	if id := e.integer(); id > 0 {
		return id
	}
	panic(unreadEvidence("recording is missing a positive " + e.path))
}

func (a requiredSetAudit) checkReplayFlags(supplied map[string]string) error {
	if repo, explicit := supplied["repo"]; explicit && !strings.EqualFold(repo, a.repo) {
		return fmt.Errorf("--repo names %s, but the record is for %q", repo, a.repo)
	}
	t := a.target
	for _, flag := range []struct{ name, recorded string }{
		{"ruleset-id", strconv.FormatInt(t.RulesetID, 10)}, {"branch", t.Branch}, {"workflow", t.Workflow},
		{"ci-app-id", strconv.FormatInt(t.CIAppID, 10)}, {"merge-bot-app-id", strconv.FormatInt(t.MergeBotAppID, 10)},
	} {
		if value, explicit := supplied[flag.name]; explicit && value != flag.recorded {
			return fmt.Errorf("--%s=%q differs from recorded %q", flag.name, value, flag.recorded)
		}
	}
	return nil
}
