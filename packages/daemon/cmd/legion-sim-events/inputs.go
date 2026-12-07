package main

import (
	"fmt"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"time"
)

const contractDigest = "f42a77e3c3616e34947c1e08fea414fe08a1f4494a9de7f8f542f28b702f1990"
const headerInputs = `api_projection arrival_manifest_digest arrival_manifest_ref arrival_multiplicity background_manifest_digest cancellation_policy_digest cohort_end cohort_from conflict_model_digest contract_artifact_ref contract_content_digest copy_conflict_scenario duration_model_digest event_source_manifest_digest fit_window_digests flake_scenario heldout_from heldout_to merger_rules mode outcome_model_digest pools recorded_window_digest reentry_model_digest repository request_input_digest required_check_manifest_digest resource_limit_manifest_digest rule_ids run_purpose runner_input_digest runner_policy_digest schema_version seed selection_input_digest simulation_end simulation_from simulator_binary_digest simulator_commit time_unit traces_workload_head validation_ref workflow_input_digest workload_revision`

type header struct {
	m                                object
	id, mode, purpose, repo          string
	from, end, cohortFrom, cohortEnd int64
	full                             bool
	pools                            map[string]object
}

func readHeader(m object) header {
	m.fields(headerInputs+" record_type run_identity initial_queue_settings dropped_predecessor_link_count jump_inference_status", "")
	require(m.s("record_type") == "header" && integer(m["schema_version"], "schema_version") == 1, "header: stale record_type or schema_version")
	require(m.s("contract_content_digest") == contractDigest, "contract_content_digest: not event-contract v19")
	require(strings.HasSuffix(m.s("contract_artifact_ref"), "/artifact/event-contract-md@v19"), "contract_artifact_ref: not the versioned event-contract v19 artifact")
	h := header{m: m, id: digestText(m["run_identity"], "run_identity"), mode: m.s("mode"), purpose: m.s("run_purpose"), repo: m.s("repository"), pools: map[string]object{}}
	require(in(h.mode, "recorded_schedule", "simulated_historical", "candidate"), "mode: unknown %s", h.mode)
	require(in(h.purpose, "capacity", "heldout_validation", "settings_reading"), "run_purpose: unknown %s", h.purpose)
	require(repository.MatchString(h.repo), "repository: invalid owner/name")
	projection := m.s("api_projection")
	require(in(projection, "full", "not_requested"), "api_projection: unknown value")
	h.full = projection == "full"
	require(h.purpose != "capacity" || h.full, "capacity purpose requires full api_projection")
	require(in(m.s("arrival_multiplicity"), "one", "manifest"), "arrival_multiplicity: unknown")
	require(h.purpose == "capacity" || m.s("arrival_multiplicity") == "one", "performance population requires multiplicity one")
	require(m.s("time_unit") == "ns", "time_unit must be ns")
	seed := m.s("seed")
	n, err := strconv.ParseUint(seed, 10, 64)
	require(err == nil && strconv.FormatUint(n, 10) == seed, "seed: not canonical uint64")
	for _, k := range strings.Fields("arrival_manifest_digest cancellation_policy_digest event_source_manifest_digest recorded_window_digest reentry_model_digest runner_input_digest runner_policy_digest selection_input_digest simulator_binary_digest workflow_input_digest required_check_manifest_digest") {
		digestText(m[k], k)
	}
	for _, k := range strings.Fields("request_input_digest background_manifest_digest resource_limit_manifest_digest") {
		if h.full {
			digestText(m[k], k)
		} else {
			require(m[k] == nil, "%s must be explicit null for not_requested", k)
		}
	}
	require(commit.MatchString(m.s("simulator_commit")), "simulator_commit: unknown, dirty or not exact commit")
	if h.mode != "recorded_schedule" {
		digestText(m["conflict_model_digest"], "conflict_model_digest")
	} else if m["conflict_model_digest"] != nil {
		digestText(m["conflict_model_digest"], "conflict_model_digest")
	}
	require(in(m.s("copy_conflict_scenario"), "fitted", "all_conflict", "no_conflict"), "copy_conflict_scenario: unknown")
	workload := m.s("workload_revision")
	if h.mode == "candidate" {
		require(commit.MatchString(workload), "workload_revision: candidate requires exact commit")
	} else {
		require(workload == "historical", "historical mode requires historical workload_revision")
	}
	if h.full && h.mode == "candidate" {
		require(m["traces_workload_head"] == workload, "traces_workload_head: candidate head must equal logical final workload")
	} else {
		require(m["traces_workload_head"] == nil, "traces_workload_head: historical or not_requested requires explicit null")
	}
	h.from, h.end = stamp(m["simulation_from"], "simulation_from"), stamp(m["simulation_end"], "simulation_end")
	h.cohortFrom, h.cohortEnd = stamp(m["cohort_from"], "cohort_from"), stamp(m["cohort_end"], "cohort_end")
	require(h.from < h.end && h.from <= h.cohortFrom && h.cohortFrom < h.cohortEnd && h.cohortEnd <= h.end, "header: cohort must lie inside collected simulation span")
	if h.purpose != "heldout_validation" {
		for _, k := range strings.Fields("fit_window_digests heldout_from heldout_to duration_model_digest outcome_model_digest") {
			require(m[k] == nil, "%s must be explicit null outside heldout_validation", k)
		}
	} else {
		require(len(stringsOf(m["fit_window_digests"], "fit_window_digests")) > 0, "fit_window_digests: no other-day fit input")
		require(stamp(m["heldout_from"], "heldout_from") == h.from && stamp(m["heldout_to"], "heldout_to") == h.end, "heldout span differs from simulation span")
		digestText(m["duration_model_digest"], "duration_model_digest")
		digestText(m["outcome_model_digest"], "outcome_model_digest")
	}
	if h.purpose == "settings_reading" {
		require(len(stringsOf(m["validation_ref"], "validation_ref")) > 0, "validation_ref: settings reading requires passing heldout streams")
	} else {
		require(m["validation_ref"] == nil, "validation_ref: must be null outside settings_reading")
	}
	require(in(m.s("flake_scenario"), "off", "fitted", "given"), "flake_scenario: unknown")
	if m["merger_rules"] != nil {
		asObject(m["merger_rules"], "merger_rules")
	}
	rules := asObject(m["rule_ids"], "rule_ids")
	rules.fields("admission merge priority", "")
	for k := range rules {
		rules.s(k)
	}
	for _, x := range list(m["pools"], "pools") {
		p := asObject(x, "pool")
		p.fields("pool_id capacity repositories competing_occupancy_digest", "")
		id := p.s("pool_id")
		require(h.pools[id] == nil, "pool_id: repeated %s", id)
		require(integer(p["capacity"], "capacity") > 0, "pool capacity not positive")
		repos := setOf(p["repositories"], "repositories")
		require(len(repos) > 0, "pool: no repository")
		digestText(p["competing_occupancy_digest"], "competing_occupancy_digest")
		if repos["cybermonklabs/legion"] {
			require(repos["cybermonklabs/oh-my-pi"] && integer(p["capacity"], "capacity") == 360, "legion and oh-my-pi require one shared 360-slot pool")
		}
		h.pools[id] = p
	}
	require(len(h.pools) > 0, "pools: no declared pool with known occupancy")
	for _, x := range list(m["initial_queue_settings"], "initial_queue_settings") {
		s := asObject(x, "initial settings")
		s.fields("repository base_branch version params", "")
		s.s("repository")
		s.s("base_branch")
		nullableText(s["version"], "version")
		queueParams(s["params"])
	}
	natural(m["dropped_predecessor_link_count"], "dropped_predecessor_link_count")
	jump := asObject(m["jump_inference_status"], "jump_inference_status")
	jump.fields("enabled reason", "")
	if !boolean(jump["enabled"], "enabled") {
		text(jump["reason"], "jump inference disabled reason")
	}
	inputs := object{}
	for _, k := range strings.Fields(headerInputs) {
		inputs[k] = m[k]
	}
	require(digest(canonical(inputs)) == h.id, "run_identity: canonical immutable input digest differs")
	return h
}

func queueParams(v any) {
	if v == nil {
		return
	}
	p := asObject(v, "queue params")
	p.fields("mergeMethod maxEntriesToBuild minEntriesToMerge maxEntriesToMerge minEntriesToMergeWaitMinutes groupingStrategy checkResponseTimeoutMinutes", "")
	p.s("mergeMethod")
	p.s("groupingStrategy")
	for _, k := range strings.Fields("maxEntriesToBuild minEntriesToMerge maxEntriesToMerge minEntriesToMergeWaitMinutes checkResponseTimeoutMinutes") {
		natural(p[k], k)
	}
}

type arrival struct {
	id, source, head, repo string
	at                     int64
	copies                 int64
}
type arrivals struct {
	expected  map[string]arrival
	sources   map[string]arrival
	maxCopies int64
}

func readManifest(path string, h header) arrivals {
	m, d := readObject(path, "arrival manifest")
	m.fields("cohort_end cohort_from n producer_revision remainder schema_version seed source_digest sources target window_digest", "")
	require(integer(m["schema_version"], "manifest.schema_version") == 1, "manifest: stale schema_version")
	m.s("producer_revision")
	digestText(m["source_digest"], "source_digest")
	digestText(m["window_digest"], "window_digest")
	require(m["window_digest"] == h.m["recorded_window_digest"], "manifest window_digest differs from header")
	lo, hi := stamp(m["cohort_from"], "cohort_from"), stamp(m["cohort_end"], "cohort_end")
	require(lo == h.cohortFrom && hi == h.cohortEnd, "manifest cohort differs from purpose's cohort")
	n, target := integer(m["n"], "manifest.n"), integer(m["target"], "target")
	src := list(m["sources"], "sources")
	require(n > 0 && int64(len(src)) == n && target >= n, "manifest n, target and sources differ")
	if h.purpose == "capacity" {
		require(target == 9440, "capacity population requires target 9440, not a performance population")
	} else {
		require(target == n, "performance population requires one copy per source")
	}
	seed := m.s("seed")
	seedN, err := strconv.ParseUint(seed, 10, 64)
	require(err == nil && strconv.FormatUint(seedN, 10) == seed, "manifest seed is not canonical uint64")
	order := make([]int, len(src))
	for i := range order {
		order[i] = i
	}
	r := rand.New(rand.NewPCG(seedN, 0))
	extra := int(target % n)
	for i := 0; i < extra; i++ {
		j := i + r.IntN(len(src)-i)
		order[i], order[j] = order[j], order[i]
	}
	remainder := stringsOf(m["remainder"], "remainder")
	require(len(remainder) == extra, "manifest remainder length differs from target mod n")
	a := arrivals{expected: map[string]arrival{}, sources: map[string]arrival{}}
	lastAt := int64(-1 << 63)
	lastNum := int64(0)
	for i, x := range src {
		s := asObject(x, "source")
		s.fields("copies head number ready_at repository", "")
		repo := s.s("repository")
		require(repo == h.repo, "mixed-repository source: %s is not %s", repo, h.repo)
		number := integer(s["number"], "number")
		require(number > 0, "source number must be positive")
		id := fmt.Sprintf("%s#%d", repo, number)
		require(a.sources[id].id == "", "manifest source repeated: %s", id)
		head := s.s("head")
		require(commit.MatchString(head), "source head is not exact commit")
		at := stamp(s["ready_at"], "ready_at")
		require(at >= lo && at < hi && at%int64(time.Second) == 0, "source ready_at is not a whole cohort second")
		require(at > lastAt || at == lastAt && number > lastNum, "manifest sources out of arrival order")
		lastAt, lastNum = at, number
		copies := integer(s["copies"], "copies")
		want := target / n
		for k := 0; k < extra; k++ {
			if order[k] == i {
				want++
				require(remainder[k] == id, "manifest remainder does not follow seed draw")
			}
		}
		require(copies == want, "source %s copies differ from target/n and remainder", id)
		a.maxCopies = max(a.maxCopies, copies)
		row := arrival{id: id, source: id, head: head, repo: repo, at: at, copies: copies}
		a.sources[id] = row
		if h.m.s("arrival_multiplicity") == "one" {
			copies = 1
		}
		for k := int64(1); k <= copies; k++ {
			if at < h.from || at >= h.end {
				continue
			}
			cp := row
			cp.id = id + "/" + strconv.FormatInt(k, 10)
			a.expected[cp.id] = cp
		}
	}
	require(d == h.m.s("arrival_manifest_digest"), "arrival_manifest_digest: expected %s got %s", h.m.s("arrival_manifest_digest"), d)
	return a
}

func sortedKeys[M ~map[string]V, V any](m M) []string {
	a := make([]string, 0, len(m))
	for k := range m {
		a = append(a, k)
	}
	sort.Strings(a)
	return a
}
