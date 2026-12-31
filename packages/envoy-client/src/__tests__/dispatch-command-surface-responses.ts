import type { ArchitectureSource } from "@legion/contracts";

export const SESSION = "session-1";
export const ISSUE = "DSP-1";
export const UUID = "01234567-0000-4000-8000-000000000001";
export const OTHER_UUID = "01234567-0000-4000-8000-000000000002";
export const ARTIFACT_ID = "01234567-0000-4000-8000-00000000000a";
const PLAN_ARTIFACT_ID = "01234567-0000-4000-8000-00000000000b";
export const AT = "2026-01-02T03:04:05Z";
const COMMIT = "1111111111111111111111111111111111111111";
const CHECK_SHA256 = "2222222222222222222222222222222222222222222222222222222222222222";

export const actor = { kind: "session", id: SESSION };

export function issueBody(key = ISSUE) {
  return {
    key,
    project: key.split("-")[0],
    number: Number(key.split("-")[1]),
    title: "Native workspace",
    status: "todo",
    priority: 1,
    rank: "0|hzzzzz:",
    labels: ["infra"],
    parent: null,
    blocked_by: [],
    advances: [
      { id: "ship-the-daemon", inherited: false },
      { id: "legion-first", inherited: true },
    ],
    advances_revision: 7,
    assignee: "person@example.com",
    claim: null,
    components: { mode: "explicit", ids: [], unknown: [], reason: null, inherited_from: null },
    external_links: [],
    route: null,
    repo: "owner/repo",
    resolved_repo: "owner/repo",
    due_date: null,
    created_by: actor,
    created_at: AT,
    updated_at: AT,
    closed_at: null,
    primary_artifact_id: ARTIFACT_ID,
    plan_artifact_id: PLAN_ARTIFACT_ID,
    last_seq: 0,
    route_status: null,
    route_holder: null,
    progress: { tasks: null, children: null },
    artifacts: [artifactBody("spec.md"), planArtifactBody()],
    open_asks: [],
    children: [],
    referenced_by_count: 0,
  };
}

export function issueReadBody(key = ISSUE, include: readonly string[] = []) {
  const {
    route_status,
    route_holder,
    progress,
    open_asks,
    children,
    referenced_by_count: _count,
    ...issue
  } = issueBody(key);
  return {
    ...issue,
    ...(include.includes("progress") ? { progress } : {}),
    ...(include.includes("open_asks") ? { open_asks } : {}),
    ...(include.includes("children") ? { children } : {}),
    ...(include.includes("reach")
      ? {
          reach: {
            route_status,
            route_holder,
            route_status_reason: null,
            holder_state: null,
            last_seen: null,
            takeable_at: null,
          },
        }
      : {}),
  };
}

export function needsChangeBody(
  key: string,
  sent: { readonly needs_add?: readonly string[]; readonly needs_remove?: readonly string[] }
) {
  const held = sent.needs_remove === undefined ? ["DSP-7"] : ["DSP-2", "DSP-7"];
  const added = (sent.needs_add ?? []).filter((blocker) => !held.includes(blocker));
  const removed = (sent.needs_remove ?? []).filter((blocker) => held.includes(blocker));
  return {
    ...issueBody(key),
    blocked_by: [...held.filter((blocker) => !removed.includes(blocker)), ...added].sort(),
    needs_change: { added, removed },
  };
}

export function versionBody() {
  return {
    number: 1,
    named: false,
    summary: null,
    authors: [actor],
    created_at: AT,
    size: 12,
  };
}

export function askBody() {
  return {
    id: UUID,
    issue_key: ISSUE,
    artifact_id: null,
    author: actor,
    question: "Which way should the release go?",
    options: [],
    multiple: false,
    urgency: "med",
    anchor: null,
    state: "open",
    answer: null,
    kind: "question",
    waiting_on: "human",
    opened_event_id: 1,
    created_at: AT,
    updated_at: AT,
  };
}

export function askReadBody() {
  return {
    ask: askBody(),
    replies: [],
    edits: [],
    answers: [],
    followers: [],
    claimant: null,
    route: null,
    route_status: null,
    route_holder: null,
  };
}

export function commentBody() {
  return {
    id: UUID,
    issue_key: ISSUE,
    artifact_id: null,
    author: actor,
    body: "Looks good.",
    anchor: null,
    state: "open",
    reply_to: null,
    created_at: AT,
    updated_at: AT,
  };
}

export function commentFollowersBody() {
  return {
    followers: [
      { session_id: SESSION, title: "Record the command surface", how: "writer" },
      { session_id: "session-2", title: "", how: "explicit" },
    ],
  };
}

export function messageBody() {
  return {
    id: UUID,
    issue_key: ISSUE,
    author: actor,
    body: "Implementation started.",
    to: [],
    created_at: AT,
    deliveries: [],
  };
}

export function artifactBody(name = "design.md", kind = "doc") {
  return {
    id: ARTIFACT_ID,
    issue_key: ISSUE,
    project: "DSP",
    slug: name.replace(/\./g, "-"),
    ref_key: `${ISSUE}/${name.replace(/\./g, "-")}`,
    name,
    kind,
    primary: name === "spec.md",
    created_by: actor,
    created_at: AT,
    versions: [versionBody()],
  };
}

function planArtifactBody() {
  return {
    ...artifactBody("plan.md"),
    id: PLAN_ARTIFACT_ID,
    versions: [versionBody(), { ...versionBody(), number: 2 }],
  };
}

export function planReviewBody() {
  return {
    id: UUID,
    artifact_id: PLAN_ARTIFACT_ID,
    version: 2,
    state: "approved",
    actor,
    reason: null,
    ask_id: null,
    kind: "plan_review",
    carries_version: null,
    created_at: AT,
  };
}

export function reviewBody() {
  return {
    id: UUID,
    artifact_id: ARTIFACT_ID,
    version: 2,
    state: "approved",
    actor: { kind: "user", id: "person@example.com", act: { session: SESSION } },
    reason: null,
    ask_id: null,
    kind: "person",
    carries_version: null,
    created_at: AT,
    content_sha256: null,
    content_sha256_source: null,
  };
}

function checkBasisBody() {
  return {
    kind: "pull_request",
    pull_request: 2712,
    commit: COMMIT,
    learned_at: { kind: "read_at", at: AT },
  };
}

function checkResultBody(read?: Record<string, unknown>) {
  return {
    id: UUID,
    issue_key: ISSUE,
    check_issue_key: ISSUE,
    check_artifact_id: ARTIFACT_ID,
    check_block_id: "k1",
    check_version: 1,
    check_sha256: CHECK_SHA256,
    role: "implementer",
    surface: "",
    run: "",
    observed: "",
    commit_sha: COMMIT,
    negative_control: "",
    failed: 0,
    skipped: 0,
    excluded: 0,
    verdict: "pass",
    screenshots: [],
    session: SESSION,
    actor,
    created_at: AT,
    event_seq: 1,
    ...(read ?? {}),
  };
}

export function issueResultsBody() {
  return {
    issue: ISSUE,
    verification_artifact_id: ARTIFACT_ID,
    checks: [
      {
        block_id: "k1",
        ref: `dispatch://${ISSUE}/artifact/verification-md#b-k1`,
        issue_key: ISSUE,
        artifact_id: ARTIFACT_ID,
        text: "The workspace opens natively.",
        when: "before_merge",
        surface: "",
        run: "",
        negative_control: "",
        version: 1,
        sha256: CHECK_SHA256,
        compared_with: [checkBasisBody()],
        pass_stands: { answer: "yes", roles: ["implementer"] },
        repo: "acme/widgets",
        results: [
          checkResultBody({
            commit_stands: { answer: "at_basis", basis: checkBasisBody() },
            check_words_moved: false,
          }),
        ],
      },
    ],
  };
}

export function checkResultRecordedBody() {
  return {
    result: checkResultBody(),
    line: `- Check k1 (before_merge): pass at ${COMMIT.slice(0, 12)}, recorded by implementer. The workspace opens natively.`,
  };
}

export function coverageBody() {
  return {
    issue: ISSUE,
    spec_artifact_id: ARTIFACT_ID,
    has_plan: true,
    requirements: [],
    gaps: ["the spec marks no requirements"],
  };
}

export function handoffBody() {
  return {
    id: UUID,
    issue_key: ISSUE,
    phase: "implement",
    version: 1,
    body: '{"schemaVersion":1,"phase":"implement","issue":"DSP-1"}',
    author: actor,
    created_at: AT,
  };
}

export const LENS = `dispatch://lens/${UUID}`;
const reasoningAuthor = { kind: "person", id: "person@example.com" };

export function findingBody(text: string) {
  return {
    address: `${LENS}#b-${OTHER_UUID}`,
    id: `lens/${UUID}#${OTHER_UUID}`,
    block_id: OTHER_UUID,
    lens: LENS,
    text,
    author: reasoningAuthor,
    created_at: AT,
    state: "live",
    visibility: "project",
  };
}

export function lensBody() {
  return {
    address: LENS,
    id: UUID,
    kind: "trade-off",
    on: `dispatch://${ISSUE}/spec`,
    verdict: null,
    triggered_by: null,
    author: reasoningAuthor,
    created_at: AT,
    state: "live",
    visibility: "project",
    findings: [findingBody("A second region doubles the write path's cost.")],
  };
}

export function riskBody() {
  return {
    address: `dispatch://risk/${OTHER_UUID}`,
    id: OTHER_UUID,
    lens: LENS,
    heading: "The migration locks the table for minutes.",
    early_warning: "Writes queue behind the migration's lock.",
    prevention: "Build the index concurrently.",
    prevented_by: [],
    author: reasoningAuthor,
    created_at: AT,
    state: "live",
    visibility: "project",
  };
}

export function constraintBody() {
  return {
    address: `dispatch://constraint/${OTHER_UUID}`,
    id: OTHER_UUID,
    standard: "RFC 9110",
    reference: "section 9.2.2, idempotent methods",
    measurement: null,
    value: null,
    taken_where: null,
    author: reasoningAuthor,
    created_at: AT,
    state: "live",
    visibility: "project",
  };
}

export function pointerBody() {
  const kind = (id: string) => ({
    address: `dispatch://lens_kind/${id}`,
    kind: "lens_kind",
    state: "live",
    visibility: "project",
  });
  return {
    node: { address: LENS, kind: "lens", state: "live", visibility: "project" },
    kind: "has_kind",
    action: "retarget",
    to: kind("botec"),
    from: kind("trade-off"),
  };
}

export function nodeStateBody(previous: string, state: string) {
  return {
    node: {
      address: `dispatch://${ISSUE}/spec#b-r-cache`,
      kind: "block",
      state,
      visibility: "project",
    },
    previous,
  };
}

export function proposedBody() {
  return {
    issue: ISSUE,
    nodes: [
      {
        node: {
          kind: "block",
          id: `${ISSUE}/spec#r-cache`,
          block_id: "r-cache",
          ref: `dispatch://${ISSUE}/spec#b-r-cache`,
          made_by: [],
          made_at: null,
          changed_by: [],
          changed_at: null,
          parent: null,
          parent_version: null,
          state: "proposed",
          visibility: "project",
        },
        excerpt: { block_id: "r-cache", text: "The cache holds every read for a minute." },
      },
    ],
  };
}

export function premortemReportBody() {
  const risk = (number: number, heading: string, preventedBy: string[], reason: string) => ({
    number,
    address: null,
    heading,
    early_warning: "A third issue parked until the graph lands.",
    prevention: "Every slice ships one visible change.",
    prevented_by: preventedBy,
    reason,
  });
  return {
    document: {
      address: `dispatch://${ISSUE}/artifact/premortem-md`,
      id: ARTIFACT_ID,
      version: 1,
      moved_to: null,
    },
    dry_run: true,
    already_converted: false,
    lens: { address: null, kind: "pre-mortem", on: `dispatch://${ISSUE}`, verdict: "Ship it." },
    risks: [
      risk(
        0,
        "Risk 0, the rewrite eats the quarter",
        [`dispatch://${ISSUE}/artifact/verification-md#b-k1`],
        "k1 fails a slice that ships nothing a user sees."
      ),
      risk(1, "1\\. Two indexers, one truth", [], "No check covers a second indexer yet."),
    ],
    summary:
      `Dry run, nothing written: converting dispatch://${ISSUE}/artifact/premortem-md (version 1) ` +
      `writes one pre-mortem lens under ${ISSUE} with 2 risks and moves the document's address to that lens.`,
  };
}

export function lensesBody() {
  const spec = `dispatch://${ISSUE}/spec`;
  const premortem = `dispatch://lens/${OTHER_UUID}`;
  const lens = (address: string, kind: string, words: string) => ({
    address,
    kind: { id: kind, words },
    on: spec,
    author: reasoningAuthor,
    created_at: AT,
    verdict: null,
    state: "live",
    visibility: "project",
    triggered_by: [] as string[],
    triggered: [] as string[],
    findings: [] as unknown[],
    risks: [] as unknown[],
  });
  const tradeOff = {
    ...lens(LENS, "trade-off", "trade-off analysis"),
    verdict: "Keep one region.",
    triggered: [premortem],
    findings: [
      {
        address: `${LENS}#b-${OTHER_UUID}`,
        text: "A second region doubles the write path's cost.",
        rank: 41,
        state: "live",
        visibility: "project",
      },
    ],
  };
  const preMortem = {
    ...lens(premortem, "pre-mortem", "the pre-mortem over failure modes"),
    triggered_by: [LENS],
    risks: [
      {
        address: `dispatch://risk/${UUID}`,
        heading: "The migration locks the table for minutes.",
        early_warning: "Writes queue behind the migration's lock.",
        prevention: "Build the index concurrently.",
        prevented_by: [],
        state: "live",
        visibility: "project",
      },
    ],
  };
  return {
    on: { address: spec, kind: "artifact", state: "live", visibility: "project" },
    lens: null,
    lenses: [tradeOff, preMortem],
    chains: [{ lenses: [tradeOff, preMortem], stopped_at: null }],
  };
}

export function stepsBody() {
  const run = {
    issue: ISSUE,
    task: "default",
    kind: "step",
    generation: 1,
    attempt: 1,
    returned_to: null,
    report: null,
  };
  return {
    issue: ISSUE,
    tasks: [
      {
        task: "default",
        steps: [
          {
            ...run,
            id: UUID,
            step: 2,
            role: "implementer",
            type: "implementation",
            agent: "legion-dsp-dsp-1-implementer",
            session: SESSION,
            model: "anthropic/claude-opus-5",
            set_model: "anthropic/claude-opus-5",
            answers: [
              { model: "anthropic/claude-opus-5", calls: 3 },
              { model: "anthropic/claude-sonnet-4-5", calls: 1 },
            ],
            started_at: AT,
            ended_at: AT,
            result: "passed",
            start_commit: COMMIT,
            end_commit: COMMIT,
            fix_check: "k-ci",
          },
          {
            ...run,
            id: OTHER_UUID,
            step: 3,
            role: "tester",
            type: "testing",
            agent: "legion-dsp-dsp-1-tester",
            session: "",
            model: "",
            set_model: "",
            answers: null,
            started_at: AT,
            ended_at: null,
            result: "",
            start_commit: COMMIT,
            end_commit: null,
            fix_check: null,
          },
        ],
      },
    ],
  };
}

export function plansBody() {
  return {
    project: "INFRA",
    total: 1,
    finished_total: 1,
    issues: [
      {
        issue: "INFRA-1",
        title: "Retry failed webhook deliveries",
        closed_at: AT,
        plan: {
          id: UUID,
          issue: "INFRA-1",
          generation: 1,
          source: "default",
          artifact_id: null,
          version: null,
          tasks: [
            {
              id: "default",
              steps: ["planner", "implementer", "tester", "reviewer", "acceptance:owner"],
            },
          ],
        },
        ratings: [
          {
            rating: 4,
            reason: "The plan fit the work.",
            step_id: OTHER_UUID,
            ended_at: "2026-01-02T02:40:05Z",
          },
        ],
        started_at: "2026-01-02T01:31:05Z",
        ended_at: "2026-01-02T03:01:05Z",
        duration_seconds: 5400,
        failed_steps: 1,
        set_model_steps: { on: 3, off: 1, unknown: 2 },
        fixes: 1,
      },
    ],
  };
}

export function architectureSource(fields: Partial<ArchitectureSource> = {}) {
  return {
    project: "CORE",
    repo: "acme/infra",
    branch: "main",
    enabled: true,
    created_by: { kind: "user", login: "sjawhar" },
    created_at: AT,
    last_sync_at: AT,
    last_commit: "abc1234",
    last_error: null,
    components: 3,
    ...fields,
  };
}

export function projectBody(provenSessions: boolean) {
  return {
    key: "CORE",
    name: "Core",
    open_asks: 0,
    gated_steps: [],
    proven_sessions: provenSessions,
    created_at: AT,
  };
}

export function deployBody() {
  return {
    id: 1,
    repo: "acme/widgets",
    program: "worker",
    commit: COMMIT,
    deployed_at: AT,
    recorded_at: AT,
    recorded_by: actor,
    source: "route",
    run_attempt: null,
    url: "",
  };
}

export function specSourceBody(project: string, repo: string, branch: string) {
  return {
    project,
    repo,
    branch,
    enabled: true,
    created_by: actor,
    created_at: AT,
    updated_at: AT,
  };
}

export function prioritiesBody() {
  return {
    priorities: [
      {
        id: "ship-the-daemon",
        title: "Ship the daemon",
        description: "The daemon runs every phase.",
        owner: "person@example.com",
        rank: "0|hzzzzz:",
        state: "live",
        made_at: AT,
        made_by: actor,
        work: {
          by_status: { backlog: 1, todo: 2, in_progress: 3, done: 0 },
          claimed: 2,
          open_asks: 1,
          closed_last_7_days: 4,
          newest_event_at: AT,
        },
      },
    ],
    work_under_no_priority: {
      count: 1,
      by_project: { DSP: 1 },
      issues: [
        {
          key: "DSP-7",
          project: "DSP",
          title: "Rotate the broker keys",
          status: "in_progress",
          assignee: "person@example.com",
          claim: null,
          advances: [],
          moved_at: null,
          moved_by: null,
          changed_at: AT,
        },
      ],
    },
    priority_work_parked: {
      count: 1,
      by_priority: { "ship-the-daemon": 1 },
      issues: [
        {
          key: "DSP-9",
          project: "DSP",
          title: "Backfill the index",
          status: "backlog",
          assignee: null,
          claim: null,
          advances: [{ id: "ship-the-daemon", inherited: true }],
          moved_at: AT,
          moved_by: actor,
          changed_at: AT,
        },
      ],
    },
  };
}
