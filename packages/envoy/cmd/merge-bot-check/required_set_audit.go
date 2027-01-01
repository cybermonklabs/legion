package main

import (
	"flag"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cmd/merge-bot-check/internal/evidence"
)

type requiredSetAudit struct {
	root                evidence.Value
	target              requiredSetTarget
	repo, profileName   string
	profile             requiredSetProfile
	now, before, branch map[string][]evidence.Value
	protectionError     error
}

func bindRequiredSet(root evidence.Value, legacy requiredSetTarget) (a requiredSetAudit, err error) {
	if unread := evidence.Decision(func() { err = a.bind(root, legacy) }); unread != nil {
		err = unread
	}
	return a, err
}

func (a *requiredSetAudit) bind(root evidence.Value, legacy requiredSetTarget) error {
	a.root = root
	a.repo = root.Field("repo").Text()
	if !repoName.MatchString(a.repo) {
		return fmt.Errorf("recording repo must name owner/repository, got %q", a.repo)
	}
	a.profileName = root.Field("profile").RequireText("recording is missing profile")
	var known bool
	a.profile, known = requiredSetProfiles[a.profileName]
	if !known {
		return fmt.Errorf("the record names the profile %q, not one of %s", a.profileName, requiredSetProfileNames())
	}
	t := root.Field("target")
	a.target = requiredSetTarget{
		RulesetID: t.Field("ruleset_id").Positive(), Branch: t.Field("branch").Text(),
		Workflow: t.Field("workflow").Text(), CIAppID: t.Field("ci_app_id").Positive(), MergeBotAppID: t.Field("merge_bot_app_id").Positive(),
	}
	if t.Field("ci_job").Missing() && t.Field("ci_check").Missing() &&
		t.Field("merge_bot_check").Missing() && t.Field("ref_prefix").Missing() {
		a.target.CIJob, a.target.CICheck = legacy.CIJob, legacy.CICheck
		a.target.MergeBotCheck, a.target.RefPrefix = legacy.MergeBotCheck, legacy.RefPrefix
	} else {
		a.target.CIJob = t.Field("ci_job").Text()
		a.target.CICheck = t.Field("ci_check").Text()
		a.target.MergeBotCheck = t.Field("merge_bot_check").Text()
		a.target.RefPrefix = t.Field("ref_prefix").Text()
	}
	if err := a.target.checkInputs(); err != nil {
		return err
	}
	a.profile.from, a.profile.to = a.target.CICheck, a.target.CICheck
	if a.profile.fromBot {
		a.profile.from = a.target.MergeBotCheck
	}
	if a.profile.toBot {
		a.profile.to = a.target.MergeBotCheck
	}
	now, before, branch := root.Field("ruleset"), root.Field("before"), root.Field("main_rules")
	a.now = indexAuditRules(now.Field("rules").Items(false, "ruleset enumerated no rules"))
	if before.Missing() || before.Null() {
		return fmt.Errorf("the record holds no --before record of ruleset %d", a.target.RulesetID)
	}
	for _, snapshot := range []evidence.Value{now, before} {
		id := snapshot.Field("id").Positive()
		if id != a.target.RulesetID {
			source := "the record"
			if snapshot.Path() == "before" {
				source = "the --before record"
			}
			return fmt.Errorf("%s.id: %s holds ruleset %d, not %d (target.ruleset_id)", snapshot.Path(), source, id, a.target.RulesetID)
		}
		if kind := snapshot.Field("target").Text(); kind != "branch" {
			return fmt.Errorf("%s.target is %q, but the audit requires a branch ruleset", snapshot.Path(), kind)
		}
	}
	a.before = indexAuditRules(before.Field("rules").Items(false, fmt.Sprintf("the --before record of ruleset %d enumerated no rules", a.target.RulesetID)))
	if branch.Missing() || branch.Null() {
		return fmt.Errorf("main_rules: the record holds no rules for %s", a.target.Branch)
	}
	applied := branch.Items(false, "no rules were read for "+a.target.Branch)
	if err := a.bindSources(now, before, applied); err != nil {
		return err
	}
	a.branch = indexAuditRules(applied)
	for _, field := range []string{"main_rules_scope", "main_protection_scope"} {
		scope := root.Field(field)
		if repo := scope.Field("repo").Text(); !strings.EqualFold(repo, a.repo) {
			return fmt.Errorf("%s.repo %q differs from recorded repo %q", field, repo, a.repo)
		}
		if branch := scope.Field("branch").Text(); branch != a.target.Branch {
			return fmt.Errorf("%s.branch %q differs from target.branch %q", field, branch, a.target.Branch)
		}
	}
	workflow := a.root.Field("ci_workflow")
	text := workflow.Field("text").RequireText("the record holds no text for " + a.target.Workflow)
	path, ref, sha := workflow.Field("path").Text(), workflow.Field("ref").Text(), workflow.Field("sha").Text()
	if repo := workflow.Field("repo").Text(); !strings.EqualFold(repo, a.repo) {
		return fmt.Errorf("ci_workflow.repo %q differs from recorded repo %q", repo, a.repo)
	}
	if path != a.target.Workflow || ref != a.target.Branch {
		return fmt.Errorf("ci_workflow.path and ci_workflow.ref: the record holds %s at %s, not %s at %s", path, ref, a.target.Workflow, a.target.Branch)
	}
	blob, err := gitBlobSHA(text, sha)
	if err != nil {
		return fmt.Errorf("ci_workflow.sha: recorded %s at %s: %w", path, ref, err)
	}
	if blob != sha {
		return fmt.Errorf("ci_workflow.sha: recorded %s at %s whose git blob hash is %s, not its sha %s", path, ref, blob, sha)
	}
	return nil
}

func (a requiredSetAudit) bindSources(now, before evidence.Value, branch []evidence.Value) error {
	readSource := func(row evidence.Value, prefix string) (rulesetSource, error) {
		kind, source := row.Field(prefix+"source_type"), row.Field(prefix+"source")
		origin := rulesetSource{kind.Text(), source.Text()}
		return origin, origin.check(a.repo, kind.Path(), source.Path())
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
		id := rule.Field("ruleset_id").Positive()
		source, err := readSource(rule, "ruleset_")
		if err != nil {
			return err
		}
		if seen, ok := sources[id]; ok && !source.matches(seen) {
			return fmt.Errorf("%s.ruleset_source_type and %s.ruleset_source name %s %q while another observation names %s %q for ruleset %d",
				rule.Path(), rule.Path(), source.kind, source.name, seen.kind, seen.name, id)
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

func indexAuditRules(rows []evidence.Value) map[string][]evidence.Value {
	byType := make(map[string][]evidence.Value)
	for _, row := range rows {
		kind := row.Field("type").Text()
		byType[kind] = append(byType[kind], row)
	}
	return byType
}

func (a requiredSetAudit) check() result {
	var out result
	target := a.target
	out.summary = append(out.summary, fmt.Sprintf("ruleset: %d on %s (%s)", target.RulesetID, target.Branch, a.repo),
		"profile: "+a.profileName, "workflow: "+target.Workflow)
	checks, checksRead := readAuditChecks(&out, "ruleset", a.now["required_status_checks"])
	if checksRead && len(checks) > 0 {
		names := make([]string, 0, len(checks))
		for _, check := range checks {
			names = append(names, check.Context)
		}
		out.summary = append(out.summary, "required checks: "+strings.Join(names, ", "))
	} else {
		out.summary = append(out.summary, "required checks: unread")
	}
	if !out.judged(func() {
		if a.protectionError != nil {
			out.unread("%v", a.protectionError)
			return
		}
		judgeEvidence(&out, func() {
			if readError := a.root.Field("main_protection_read_error").OptionalText(); readError != "" {
				out.unread("%s", readError)
				return
			}
			a.checkProtection(&out)
		})
	}) {
		out.summary = append(out.summary, "classic branch protection: unread")
	}
	judgeEvidence(&out, func() {
		at := a.root.Field("ruleset").Field("enforcement")
		enforcement := at.RequireText(fmt.Sprintf("ruleset %d records no enforcement", target.RulesetID))
		if enforcement != "active" {
			out.fail("ruleset %d enforcement is %s, not active, so GitHub requires none of its checks", target.RulesetID, enforcement)
		}
	})
	beforeChecks, beforeRead := readAuditChecks(&out, "the --before record", a.before["required_status_checks"])
	applied := a.checkBranchRules(&out)
	branchChecks, branchRead := readAuditChecks(&out, target.Branch, applied["required_status_checks"])
	var dispatchApp int64
	var currentVerification, branchVerification bool
	checkSetsRead := judgeEvidence(&out, func() {
		app := a.root.Field("dispatch_app_id")
		switch {
		case !app.Missing():
			dispatchApp = app.Integer()
			if dispatchApp <= 0 {
				app.Unread(fmt.Sprintf("the record's dispatch_app_id %d is not an App id", dispatchApp))
			}
		case requiresAuditVerification(checks) || requiresAuditVerification(beforeChecks) || requiresAuditVerification(branchChecks):
			app.Unread("recording is missing dispatch_app_id (DISPATCH_APP_ID for " + checknames.DispatchVerificationCheck + ")")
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
	return out
}

func readAuditChecks(out *result, source string, rules []evidence.Value) ([]requiredCheck, bool) {
	if len(rules) == 0 {
		out.unread("no required status checks were read from %s", source)
		if source == "ruleset" {
			out.unread("ruleset enumerated no required checks")
		}
		return nil, false
	}
	var checks []requiredCheck
	allRead := true
	for _, rule := range rules {
		ok := judgeEvidence(out, func() {
			params := rule.Field("parameters")
			if params.Null() {
				params.Unread("required_status_checks is null with its parameters")
			}
			params = params.ParameterObject()
			for _, row := range params.Field("required_status_checks").Items(false, "enumerated no checks") {
				checks = append(checks, requiredCheck{row.Field("context").Text(), row.Field("integration_id").OptionalInteger()})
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
			if row.Field("parameters").Field("strict_required_status_checks_policy").Boolean() {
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
		params := rule.Field("parameters")
		judgeEvidence(out, func() {
			if !params.Field("require_code_owner_review").Boolean() {
				out.fail("ruleset %d's pull_request rule requires require_code_owner_review to be true", id)
			}
		})
		judgeEvidence(out, func() {
			if params.Field("require_last_push_approval").Boolean() {
				out.fail("ruleset %d's pull_request rule requires an approval of the last push, which the cutover keeps off", id)
			}
		})
		judgeEvidence(out, func() {
			for _, method := range params.Field("allowed_merge_methods").TextList(false, "enumerated no merge methods") {
				if method != "squash" {
					out.fail("ruleset %d allows merge method %s, not squash alone", id, method)
				}
			}
		})
		judgeEvidence(out, func() {
			reviews := params.Field("required_approving_review_count").Integer()
			switch {
			case reviews < 0 || reviews > 1:
				out.fail("ruleset %d's pull_request rule requires %d approving reviews; the cutover allows only 0 or 1", id, reviews)
			case reviews == 0 && verificationRead && !verification:
				out.fail("ruleset %d's pull_request rule requires %d approving reviews while the Dispatch check is not required from its own App on %s", id, reviews, branch)
			}
		})
	}
}

func (a requiredSetAudit) checkBranchRules(out *result) map[string][]evidence.Value {
	ids := make(map[int64]struct{})
	applied := make(map[string][]evidence.Value)
	branch, selected := a.target.Branch, a.target.RulesetID
	for _, kind := range slices.Sorted(maps.Keys(a.branch)) {
		for _, rule := range a.branch[kind] {
			id := rule.Field("ruleset_id").Positive()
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
			compareAuditParameters(out, kind, applied[kind][i].Field("parameters"), a.now[kind][i].Field("parameters"), true, func(diff evidence.Difference) {
				out.fail("%s's %s rule from ruleset %d differs between %s and %s", branch, kind, selected, diff.LeftPath, diff.RightPath)
			})
		}
	}
	return applied
}

func (a requiredSetAudit) checkSnapshots(out *result) {
	target, profile, change := a.target, a.profileName, intendedChange(a.profile)
	now, before := a.root.Field("ruleset"), a.root.Field("before")
	for _, field := range []string{"name", "enforcement"} {
		judgeEvidence(out, func() {
			current, old := now.Field(field).Text(), before.Field(field).Text()
			if current != old {
				out.fail("ruleset %d has %s %q, and the --before record has %q; the profile %s changes %s", target.RulesetID, field, current, old, profile, change)
			}
		})
	}
	judgeEvidence(out, func() {
		left, right := now.Field("conditions"), before.Field("conditions")
		if right.Missing() && !left.Missing() {
			right.Unread("the --before record holds no conditions for comparison")
		}
		comparison := evidence.Compare(branchConditions, left, right)
		for _, path := range comparison.Unread {
			out.unread("ruleset %d's conditions are unread: %s was not read", target.RulesetID, path)
		}
		for _, diff := range comparison.Differences {
			out.fail("ruleset %d has conditions that differ between %s and %s; the profile %s changes %s", target.RulesetID, diff.LeftPath, diff.RightPath, profile, change)
		}
	})
	var currentActors, oldActors []bypassActor
	currentRead := judgeEvidence(out, func() {
		currentActors = readAuditActors(now.Field("bypass_actors"))
		checkBypassActors(out, ruleset{BypassActors: currentActors})
	})
	oldRead := judgeEvidence(out, func() { oldActors = readAuditActors(before.Field("bypass_actors")) })
	if currentRead && oldRead && bypassList(currentActors) != bypassList(oldActors) {
		out.fail("ruleset %d's bypass_actors are %s, and the --before record's are %s; the profile %s changes %s", target.RulesetID, bypassList(currentActors), bypassList(oldActors), profile, change)
	}
	for _, kind := range unionKeys(a.now, a.before) {
		if len(a.now[kind]) != len(a.before[kind]) {
			out.fail("ruleset %d has %d %s rules, and the --before record has %d", target.RulesetID, len(a.now[kind]), kind, len(a.before[kind]))
			continue
		}
		for i := range a.now[kind] {
			compareAuditParameters(out, kind, a.now[kind][i].Field("parameters"), a.before[kind][i].Field("parameters"), false, func(diff evidence.Difference) {
				out.fail("ruleset %d's %s rule differs between %s and %s; the profile %s changes %s", target.RulesetID, kind, diff.LeftPath, diff.RightPath, profile, change)
			})
		}
	}
	if a.profile.unwritten {
		judgeEvidence(out, func() {
			readTime := func(snapshot evidence.Value) time.Time {
				at := snapshot.Field("updated_at")
				at.RequireText("updated_at is unread, so a write after the record cannot be ruled out")
				return at.Timestamp()
			}
			current, old := readTime(now), readTime(before)
			if current.After(old) {
				out.fail("ruleset %d was written at %s, after the --before record's %s, so it is not the ruleset of a rollback that wrote nothing", target.RulesetID, current.Format(time.RFC3339), old.Format(time.RFC3339))
			}
		})
		judgeEvidence(out, func() {
			readTime := func(key string) time.Time {
				at := a.root.Field(key)
				at.RequireText("recording is missing " + key)
				return at.Timestamp()
			}
			taken, started := readTime("before_taken"), readTime("rollback_started")
			out.summary = append(out.summary, fmt.Sprintf("--before-taken=%s --rollback-started=%s", taken.Format(time.RFC3339Nano), started.Format(time.RFC3339Nano)))
			if taken.After(started) {
				out.fail("the --before record was taken at %s, after the rollback started at %s, so it is not the record of the cutover's start", taken.Format(time.RFC3339), started.Format(time.RFC3339))
			}
		})
	}
}

func readAuditActors(list evidence.Value) []bypassActor {
	var actors []bypassActor
	for _, row := range list.Items(false, "no bypass actor was read from "+list.Path()) {
		actors = append(actors, bypassActor{row.Field("actor_id").OptionalInteger(), row.Field("actor_type").Text(), row.Field("bypass_mode").Text()})
	}
	return actors
}

func (a requiredSetAudit) checkProtection(out *result) {
	response := a.root.Field("main_protection")
	if response.Missing() || response.Null() {
		response.Unread("the record holds no classic branch protection for " + a.target.Branch)
	}
	status := response.Field("http_status").Integer()
	message := response.Field("message").OptionalText()
	enabled := response.Field("enabled")
	checks := response.Field("required_status_checks")
	switch {
	case status == http.StatusNotFound && message == "Branch not protected":
		switch {
		case !checks.Missing() && !checks.Null():
			out.unread(`HTTP 404 "Branch not protected" conflicts with main_protection.required_status_checks`)
		case !enabled.Missing() && enabled.Boolean():
			out.unread(`HTTP 404 "Branch not protected" conflicts with main_protection.enabled`)
		default:
			out.summary = append(out.summary, `classic branch protection: HTTP 404 "Branch not protected"`)
		}
		return
	case status != http.StatusOK:
		out.unread("%s's classic branch protection is unreadable: HTTP %d %q", a.target.Branch, status, message)
		return
	case message != "":
		response.Field("message").Unread(fmt.Sprintf("HTTP 200 contains a GitHub error message %q", message))
		return
	case !enabled.Missing() && !enabled.Boolean():
		out.summary = append(out.summary, "classic branch protection: HTTP 200 with enabled=false")
		return
	case checks.Null():
		out.summary = append(out.summary, "classic branch protection: HTTP 200 with no required_status_checks object")
		return
	}
	checks.RequireObject("recording is missing main_protection.required_status_checks from the HTTP 200 response")
	contexts, entries := checks.Field("contexts"), checks.Field("checks")
	if contexts.Missing() && entries.Missing() {
		contexts.Unread("no required status check was read from the branch protection response")
	}
	names := contexts.TextList(true, "is missing or is not a list")
	for _, entry := range entries.Items(true, "is missing or is not a list") {
		names = append(names, entry.Field("context").Text())
	}
	if len(names) == 0 {
		checks.Unread("no required status check was read from the branch protection response")
	}
	slices.Sort(names)
	out.fail("%s's classic branch protection requires status checks %s, beside ruleset %d", a.target.Branch, strings.Join(slices.Compact(names), ", "), a.target.RulesetID)
}

func (a requiredSetAudit) checkWorkflow(out *result) {
	workflow := a.root.Field("ci_workflow")
	top, err := evidence.FromYAML(workflow.Field("text").Text())
	if err != nil {
		out.unread("%s: %v", a.target.Workflow, err)
		return
	}
	judgeEvidence(out, func() {
		top.RequireObject("not a YAML mapping")
		triggers, config := workflowTriggers(top)
		jobs := top.Field("jobs")
		if err := evidence.Decision(func() {
			if jobs.Missing() || len(jobs.Keys()) == 0 {
				jobs.Unread("the workflow enumerated no jobs")
			}
		}); err != nil {
			out.unread("%s: its jobs: %v", a.target.Workflow, err)
			return
		}
		out.summary = append(out.summary, fmt.Sprintf("%s at %s (blob %s) triggers: %s", a.target.Workflow, workflow.Field("ref").Text(), workflow.Field("sha").Text(), strings.Join(triggers, ", ")))
		a.target.checkPullRequestWorkflow(out, top, triggers, config, a.profileName, a.profile.trigger)
	})
}

func (a requiredSetAudit) checkReplayFlags(fs *flag.FlagSet) error {
	if suppliedFlag(fs, "repo") {
		repo := fs.Lookup("repo").Value.String()
		if !strings.EqualFold(repo, a.repo) {
			return fmt.Errorf("--repo names %s, but the record is for %q", repo, a.repo)
		}
	}
	t := a.target
	for _, flag := range []struct{ name, recorded string }{
		{"ruleset-id", strconv.FormatInt(t.RulesetID, 10)}, {"branch", t.Branch}, {"workflow", t.Workflow},
		{"ci-app-id", strconv.FormatInt(t.CIAppID, 10)}, {"merge-bot-app-id", strconv.FormatInt(t.MergeBotAppID, 10)},
		{"ci-job", t.CIJob}, {"ci-check", t.CICheck}, {"merge-bot-check", t.MergeBotCheck}, {"ref-prefix", t.RefPrefix},
	} {
		if suppliedFlag(fs, flag.name) {
			if value := fs.Lookup(flag.name).Value.String(); value != flag.recorded {
				return fmt.Errorf("--%s=%q differs from recorded %q", flag.name, value, flag.recorded)
			}
		}
	}
	return nil
}
