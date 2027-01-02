import { z } from "zod";
import { experimentIdSchema, issueKeySchema, pageSize } from "../../../shared/contract";
import {
  sessionSkillsSchema,
  skillOfferInventoryUnknownSource,
  skillSubagentsLoadingCode,
  skillSubagentsLoadingSource,
  skillSubagentsReplacedCode,
  skillSubagentsReplacedSource,
  skillSubagentsSchema,
  skillTranscriptCoverageUnknownDetail,
  skillTranscriptCoverageUnknownSource,
  workflowSkillSessionsLoadingSource,
  workflowSkillSessionsReplacedSource,
  workflowSkillSessionsSchema,
} from "../../../shared/skills";
import {
  finishedIssueStatus,
  laneMarks,
  markerFilterParam,
  markerFilters,
  markersSchema,
  rolesSchema,
  sessionRowSchema,
  sessionsSchema,
  subagentsSchema,
  summarySchema,
  timelineCompactionsParam,
  timelineFinishedParam,
  timelinePageSchema,
  transcriptSchema,
} from "../../../shared/timeline";
import type { Parameter, Route, RouteContext } from "../../http";
import { defineRoute, HttpError } from "../../http";
import { readSessionCutCoverage } from "../../model";
import { cursorParameter, identifier, param, withPage } from "../../pages";
import {
  iso,
  readHostCoverage,
  type SelectionRead,
  staleGeneration,
  withSelection,
} from "../../selection";
import { TranscriptObservationError, transcriptCoverageDetails } from "../../sources";
import { ReplicaCutError, replicaStatusCoverage, withReplicaScope } from "../../sources/replica";
import type { SurfaceDependencies } from "../../surface-modules";
import { TimelineRead } from "./read";
import {
  readSessionSkills,
  readSkillHostLoads,
  readSkillParent,
  readSkillSubagents,
  readWorkflowSkillHosts,
  readWorkflowSkillSessions,
  skillHostLoadOverlaps,
  withSkillReplica,
} from "./skills";
import { timelineSurface } from "./storage";
import { readSubagents } from "./subagents";

export { migrations, refresh } from "./storage";

// A page ends at its last row's active effort in the window (milliseconds) and its key.
const issuePosition = z.tuple([z.int().nonnegative(), issueKeySchema]);
const experimentPosition = z.tuple([z.int().nonnegative(), experimentIdSchema]);
const rolePosition = z.tuple([z.int().nonnegative(), identifier]);
const sessionPosition = z.tuple([z.int(), identifier, identifier]);
const timePosition = z.tuple([z.int(), identifier]);
const markerFilter = z.enum(markerFilters);
const issueParameter = {
  name: "issue",
  description: "The issue key from the Timeline row. Use only with an issue scope.",
};
const generationParameter = {
  name: "generation",
  required: true,
  description: "The generation from the Timeline receipt.",
};
const hostParameter = { name: "host", description: "The host from the selected session." };
const sessionParameter = {
  name: "session",
  description: "The identifier of the selected session. Use it with host.",
};
const issueParameters = [
  issueParameter,
  {
    name: "experimentId",
    description: "The experiment from the Timeline row. Use only with an experiment scope.",
  },
  generationParameter,
];
const markerParameters = [
  ...issueParameters,
  hostParameter,
  sessionParameter,
  cursorParameter,
  { name: "visibilityRevision", description: "Use 1 to include the marker visibility revision." },
  {
    name: markerFilterParam,
    description: `One of ${markerFilters.join(", ")} (the default is all): comments lists comments by people, status lists issue creations, status changes and closings, and asks lists ask events.`,
  },
];
const sessionParameters: Parameter[] = [
  ...issueParameters,
  { ...hostParameter, required: true },
  { ...sessionParameter, required: true },
];
const transcriptParameters = [...sessionParameters, cursorParameter];

function groupKey(context: RouteContext): string {
  if (context.selection.scope.kind === "experiments") {
    if (context.url.searchParams.has("issue"))
      throw new HttpError(400, "invalid_row", "Use an experiment, not an issue, in this scope.");
    return param(context.url, "experimentId", experimentIdSchema, true);
  }
  if (context.url.searchParams.has("experimentId"))
    throw new HttpError(400, "invalid_row", "Use an issue, not an experiment, in this scope.");
  return param(context.url, "issue", issueKeySchema, true);
}

type SessionTarget = { issue: string; host: string; session: string };

function sessionTarget(context: RouteContext): SessionTarget {
  return {
    issue: groupKey(context),
    host: param(context.url, "host", identifier, true),
    session: param(context.url, "session", identifier, true),
  };
}

function checkSession(
  model: SurfaceDependencies["model"],
  selection: SelectionRead,
  { issue, host, session }: SessionTarget
) {
  const read = new TimelineRead(model, selection);
  read.checkIssue(issue);
  read.checkSession(issue, host, session);
  return read.coverage({ issue, host, sessionId: session });
}

function mappedSessionRole(read: TimelineRead, issue: string, host: string, session: string) {
  try {
    return read.checkSession(issue, host, session);
  } catch (error) {
    if (!(error instanceof HttpError) || error.code !== "session_not_in_scope") throw error;
    return undefined;
  }
}

const hostLoadInProgress = "Host load in progress.";
const childReplacement = "Later records may have replaced committed child links.";
const workflowReplacement =
  "Later records may have replaced committed sessions named by workflow visits.";
const workflowTranscriptUnproved =
  "Some workflow visits lack a transcript with a start time that can be verified at this generation's cutoff.";
const workflowHostUnchecked = "This host's load was not checked before reading workflow sessions.";
const childBatchesPending = "Some child transcript batches did not commit before this generation.";

function skillCoverage(
  source: string,
  host: string | null,
  detail: string,
  state: "partial" | "unknown" = "partial"
) {
  return { source, host, through: null, state, detail };
}

function skillsRoute(
  model: SurfaceDependencies["model"],
  store: SurfaceDependencies["store"],
  subagents = false
) {
  return defineRoute<unknown>({
    path: subagents ? "/api/timeline/skill-subagents" : "/api/timeline/skills",
    experiments: true,
    readsStore: true,
    schema: subagents ? skillSubagentsSchema : sessionSkillsSchema,
    summary: subagents
      ? "List the selected session's subagents."
      : "Read skill evidence for one session.",
    failures: {
      409: subagents
        ? `The generation changed or the child list is incomplete: skill_transcript_absent, skill_transcript_loading, skill_transcript_changed, ${skillSubagentsLoadingCode}, or ${skillSubagentsReplacedCode}.`
        : `The generation changed or the requested child cannot be verified: ${skillSubagentsLoadingCode} or ${skillSubagentsReplacedCode}.`,
      503: "The pinned replica could not serve the selected Skills evidence.",
    },
    parameters: [
      ...sessionParameters,
      {
        name: "parent",
        description:
          "The immediate parent of a subagent opened from a Skills list. Its parent chain must reach a session verified in the selected row.",
      },
      ...(subagents
        ? [{ name: "offset", description: "First subagent to return." }]
        : [
            {
              name: "period",
              description:
                "Use window for calls and reads in the selected window or before for earlier calls and reads. The default and window responses include offer context captured before the window ends.",
            },
          ]),
    ],
    async handle(context) {
      const target = sessionTarget(context);
      const period = subagents
        ? undefined
        : param(context.url, "period", z.enum(["window", "before"]), false);
      const parent = param(context.url, "parent", identifier, false);
      const isIssue = context.selection.scope.kind !== "experiments";
      const selectionRead = withSelection(
        model,
        context.selection,
        (selection) => {
          const read = new TimelineRead(model, selection);
          read.checkIssue(target.issue);
          const selectedRole =
            !isIssue && !parent
              ? read.checkSession(target.issue, target.host, target.session)
              : mappedSessionRole(read, target.issue, target.host, target.session);
          const mapped = selectedRole !== undefined;
          const hostCoverage = model.db
            .query<
              {
                through: number | null;
                complete_through: number | null;
                state: string;
                detail: string | null;
              },
              [string]
            >(
              "SELECT through, complete_through, state, detail FROM coverage WHERE source = 'transcripts' AND host = ?"
            )
            .get(target.host);
          const receipt = read.coverage(
            mapped
              ? { issue: target.issue, host: target.host, sessionId: target.session }
              : { issue: target.issue }
          );
          const selectedHostCoverage = receipt.coverage.some(
            (row) => row.source === "transcripts" && row.host === target.host
          )
            ? undefined
            : readHostCoverage(model.db, selection, {
                sql: "SELECT $host AS host, $session AS session_id",
                bindings: { host: target.host, session: target.session },
              }).find((row) => row.source === "transcripts");
          return {
            from: selection.from,
            to: selection.to,
            observedAt: selection.observedAt,
            mapped,
            selectedRole,
            mappedCoverage: mapped
              ? readSessionCutCoverage(
                  model.db,
                  selection.receipt.generation,
                  target.host,
                  target.session
                )
              : undefined,
            hostCoverage,
            receipt,
            selectedHostCoverage,
          };
        },
        param(context.url, "generation", identifier, true)
      );
      const {
        from,
        to,
        observedAt,
        receipt,
        mapped,
        selectedRole,
        mappedCoverage,
        hostCoverage,
        selectedHostCoverage,
      } = selectionRead;
      const pinnedHoldDetail =
        hostCoverage?.complete_through === null &&
        (hostCoverage.state === "partial" ||
          hostCoverage.through !== null ||
          (hostCoverage.state === "unknown" &&
            hostCoverage.detail === transcriptCoverageDetails.held))
          ? hostCoverage.detail || transcriptCoverageDetails.held
          : null;
      const scopeCut = {
        from,
        to,
        observedAt,
        host: target.host,
        issue: isIssue ? target.issue : "",
      };
      const cut = { ...scopeCut, session: target.session };
      function checkGeneration() {
        if (model.current()?.id !== receipt.generation) throw staleGeneration();
      }
      const result = await withSkillReplica(
        store,
        context.signal,
        receipt.coverage,
        !subagents && period !== "before",
        async () => {
          const hosts = [target.host];
          const loadsBefore = await readSkillHostLoads(store, hosts, observedAt, context.signal);
          checkGeneration();
          async function hostLoadHeld() {
            const loadsAfter = await readSkillHostLoads(store, hosts, observedAt, context.signal);
            checkGeneration();
            return skillHostLoadOverlaps(target.host, loadsBefore, loadsAfter);
          }
          async function readWorkflowSession(session: string) {
            const { rows } = await readWorkflowSkillSessions(
              store,
              { ...scopeCut, session },
              1,
              context.signal
            );
            checkGeneration();
            return rows[0];
          }

          let parentVerified = false;
          if (parent) {
            const seen = new Set([target.session]);
            let ancestor: string | null = parent;
            while (ancestor !== null && !seen.has(ancestor)) {
              context.signal.throwIfAborted();
              const session = ancestor;
              seen.add(session);
              parentVerified = withSelection(
                model,
                context.selection,
                (selection) => {
                  const read = new TimelineRead(model, selection);
                  return mappedSessionRole(read, target.issue, target.host, session) !== undefined;
                },
                receipt.generation
              );
              if (parentVerified) break;
              ancestor = await readSkillParent(
                store,
                { ...scopeCut, child: session },
                context.signal
              );
              checkGeneration();
              if (ancestor === null && isIssue)
                parentVerified = (await readWorkflowSession(session)) !== undefined;
            }
          }
          const childPage =
            parentVerified && parent
              ? await readSkillSubagents(
                  store,
                  { ...cut, session: parent, child: target.session, limit: 1, offset: 0 },
                  context.signal
                )
              : null;
          if (childPage) checkGeneration();
          const child = childPage?.rows[0];
          if (!child && childPage && !childPage.contradicts) {
            const held = await hostLoadHeld();
            if (childPage.replaced)
              throw new HttpError(
                409,
                skillSubagentsReplacedCode,
                held ? `${childReplacement} ${hostLoadInProgress}` : childReplacement
              );
            if (held || childPage.loading)
              throw new HttpError(
                409,
                skillSubagentsLoadingCode,
                held
                  ? hostLoadInProgress
                  : "The child transcript batch was not committed before the selected generation."
              );
          }
          const visit =
            !mapped && isIssue && !parent ? await readWorkflowSession(target.session) : undefined;
          if (!mapped && !parent && isIssue && !visit) {
            const visitHosts = await readWorkflowSkillHosts(store, cut, context.signal);
            checkGeneration();
            if (
              visitHosts.some(({ host, touched }) => host === target.host && touched === 1) &&
              (await hostLoadHeld())
            )
              throw new HttpError(409, skillSubagentsLoadingCode, hostLoadInProgress);
          }
          if (parent ? !child : !mapped && !visit)
            throw new HttpError(
              404,
              "session_not_in_scope",
              "The session is not in this row and window."
            );
          if (selectedHostCoverage) receipt.coverage.push(selectedHostCoverage);
          if (subagents) {
            const offset = Number(
              param(context.url, "offset", z.string().regex(/^[0-9]{1,6}$/), false) ?? 0
            );
            const limit = 20;
            const {
              rows,
              total,
              transcriptIssue: parentIssue,
              loading,
              replaced,
            } = await readSkillSubagents(
              store,
              { ...cut, child: "", offset, limit },
              context.signal
            );
            checkGeneration();
            const held = await hostLoadHeld();
            const transcriptIssue =
              (held || pinnedHoldDetail) && parentIssue?.source === "skill transcript absent"
                ? null
                : parentIssue;
            const hostCompleteThrough = hostCoverage?.complete_through ?? null;
            const hostLag =
              hostCompleteThrough !== null && hostCompleteThrough < to
                ? `Transcripts from ${target.host} are complete through ${iso(hostCompleteThrough)}. Later child links may still be loading.`
                : null;
            const hostDetail =
              hostCompleteThrough === null
                ? (pinnedHoldDetail ??
                  hostCoverage?.detail ??
                  "The store has no complete transcript coverage for this host.")
                : hostLag;
            const loadingDetail = [
              loading ? childBatchesPending : null,
              held ? hostLoadInProgress : null,
              hostDetail,
            ]
              .filter(Boolean)
              .join(" ");
            if (total === 0) {
              if (transcriptIssue)
                throw new HttpError(
                  409,
                  transcriptIssue.code,
                  [
                    transcriptIssue.detail,
                    replaced ? childReplacement : null,
                    loading ? childBatchesPending : null,
                    held ? hostLoadInProgress : null,
                    hostDetail,
                  ]
                    .filter(Boolean)
                    .join(" ")
                );
              if (replaced)
                throw new HttpError(
                  409,
                  skillSubagentsReplacedCode,
                  [childReplacement, loadingDetail].filter(Boolean).join(" ")
                );
              if (loadingDetail) throw new HttpError(409, skillSubagentsLoadingCode, loadingDetail);
            }
            if (loadingDetail)
              receipt.coverage.push(
                skillCoverage(skillSubagentsLoadingSource, target.host, loadingDetail)
              );
            if (replaced)
              receipt.coverage.push(
                skillCoverage(skillSubagentsReplacedSource, target.host, childReplacement)
              );
            if (transcriptIssue)
              receipt.coverage.push(
                skillCoverage(transcriptIssue.source, target.host, transcriptIssue.detail)
              );
            return {
              receipt,
              subagents: rows.map(({ sessionId, role }) => ({ sessionId, role })),
              total,
              next: offset + rows.length < total ? offset + rows.length : null,
            };
          }
          const { transcriptIssue, offerIssue, sessions } = await readSessionSkills(
            store,
            { ...cut, selectedRole: child?.role ?? selectedRole ?? visit?.role ?? null },
            context.signal,
            period === "before" ? "before" : period === "window" ? "window" : "all"
          );
          checkGeneration();
          const holdDetail = [pinnedHoldDetail, (await hostLoadHeld()) ? hostLoadInProgress : null]
            .filter(Boolean)
            .join(" ");
          const hostCoverageIssue =
            !hostCoverage || hostCoverage.state === "unknown"
              ? {
                  source: skillTranscriptCoverageUnknownSource,
                  detail: hostCoverage?.detail?.trim() || skillTranscriptCoverageUnknownDetail,
                }
              : null;
          const countIssue = holdDetail
            ? {
                source:
                  transcriptIssue?.source === "skill transcript changed"
                    ? transcriptIssue.source
                    : "skill transcript loading",
                detail: [
                  transcriptIssue?.source === "skill transcript absent"
                    ? null
                    : transcriptIssue?.detail,
                  holdDetail,
                ]
                  .filter(Boolean)
                  .join(" "),
              }
            : (transcriptIssue ?? hostCoverageIssue);
          if (holdDetail) sessions[0].offered = null;
          if (countIssue) {
            sessions[0].callsObserved = null;
            receipt.coverage.push(
              skillCoverage(countIssue.source, target.host, countIssue.detail, "unknown")
            );
          }
          if (offerIssue && !holdDetail)
            receipt.coverage.push(
              skillCoverage(skillOfferInventoryUnknownSource, target.host, offerIssue, "unknown")
            );
          if (mappedCoverage) sessions[0].cutCoverage = mappedCoverage;
          return { receipt, sessions };
        }
      );
      checkGeneration();
      return result;
    },
  });
}

function workflowSkillsRoute(
  model: SurfaceDependencies["model"],
  store: SurfaceDependencies["store"]
) {
  return defineRoute({
    path: "/api/timeline/workflow-skill-sessions",
    readsStore: true,
    schema: workflowSkillSessionsSchema,
    summary: "Find sessions named by an issue's workflow visits that have no mapped issue link.",
    failures: { 503: "The pinned replica could not serve the selected workflow sessions." },
    parameters: [issueParameter, generationParameter],
    async handle(context) {
      const issue = groupKey(context);
      const cut = withSelection(
        model,
        context.selection,
        (selection) => {
          const read = new TimelineRead(model, selection);
          read.checkIssue(issue);
          return {
            receipt: read.coverage({ issue }),
            from: selection.from,
            to: selection.to,
            observedAt: selection.observedAt,
          };
        },
        param(context.url, "generation", identifier, true)
      );
      const { from, to, observedAt, receipt } = cut;
      const selection = { from, to, observedAt, issue, host: "", session: "" };
      function checkGeneration() {
        if (model.current()?.id !== receipt.generation) throw staleGeneration();
      }
      const result = await withSkillReplica(
        store,
        context.signal,
        receipt.coverage,
        false,
        async () => {
          const visitHosts = await readWorkflowSkillHosts(store, selection, context.signal);
          checkGeneration();
          const hostsBefore = new Set([
            ...receipt.coverage.flatMap(({ source, host }) =>
              source === "transcripts" && host ? [host] : []
            ),
            ...visitHosts.map(({ host }) => host),
          ]);
          const loadsBefore = hostsBefore.size
            ? await readSkillHostLoads(store, [...hostsBefore].sort(), observedAt, context.signal)
            : null;
          checkGeneration();
          const limit = 100;
          const { rows, replaced, transcriptUnproved } = await readWorkflowSkillSessions(
            store,
            selection,
            limit + 1,
            context.signal
          );
          checkGeneration();
          const hostsAfter = [...new Set([...hostsBefore, ...rows.map(({ host }) => host)])].sort();
          if (hostsAfter.length) {
            const loadsAfter = await readSkillHostLoads(
              store,
              hostsAfter,
              observedAt,
              context.signal
            );
            checkGeneration();
            for (const host of hostsAfter) {
              const checkedBefore = loadsBefore !== null && hostsBefore.has(host);
              const held = checkedBefore
                ? skillHostLoadOverlaps(host, loadsBefore, loadsAfter)
                : loadsAfter.get(host)?.open === 1;
              if (held || !checkedBefore)
                receipt.coverage.push(
                  skillCoverage(
                    workflowSkillSessionsLoadingSource,
                    host,
                    held ? hostLoadInProgress : workflowHostUnchecked
                  )
                );
            }
          }
          if (transcriptUnproved)
            receipt.coverage.push(
              skillCoverage(workflowSkillSessionsLoadingSource, null, workflowTranscriptUnproved)
            );
          if (replaced)
            receipt.coverage.push(
              skillCoverage(workflowSkillSessionsReplacedSource, null, workflowReplacement)
            );
          return {
            receipt,
            sessions: rows.slice(0, limit),
            truncated: rows.length > limit,
          };
        }
      );
      checkGeneration();
      return result;
    },
  });
}

export function routes({
  model,
  sources,
  dispatchOrigin,
  store,
}: Omit<SurfaceDependencies, "store"> & Partial<Pick<SurfaceDependencies, "store">>): Route[] {
  function transcriptRequest(context: RouteContext) {
    const target = sessionTarget(context);
    const { issue, host, session } = target;
    return withPage(
      model,
      context,
      timePosition,
      [issue, host, session],
      ({ read: selection, after, page }) => {
        const { from, to, observedAt } = selection;
        return {
          host,
          session,
          receipt: checkSession(model, selection, target),
          from,
          to,
          observedAt,
          after,
          page,
        };
      },
      param(context.url, "generation", identifier, true)
    );
  }
  return [
    defineRoute({
      path: "/api/timeline/summary",
      experiments: true,
      schema: summarySchema,
      summary: "Read totals for the selected scope and window.",
      handle: ({ selection }) =>
        withSelection(model, selection, (snapshot) => {
          const read = new TimelineRead(model, snapshot);
          return { receipt: read.coverage(), totals: read.totals(false).totals };
        }),
    }),
    defineRoute({
      path: "/api/timeline",
      experiments: true,
      schema: timelinePageSchema,
      summary:
        "Read activity in the selected window. Issues and experiments are ordered by active effort (model and tools) in the window, highest first, then by key. An issue scope lists issues that are not done; `finished=1` lists the done issues instead. The first page has the totals, the density and the number of done issues; a later page (with `cursor`), and every page of done issues, has only its rows.",
      parameters: [
        cursorParameter,
        { ...generationParameter, required: false },
        {
          name: timelineCompactionsParam,
          description: "Use 1 to include recorded scope compactions on the first issue page.",
        },
        {
          name: timelineFinishedParam,
          description: `Use 1 to list only the issues whose status is ${finishedIssueStatus}, or 0 (the default) to list only the others. Use only with an issue scope.`,
        },
      ],
      handle(context) {
        const generation = param(context.url, "generation", identifier);
        const compactions = param(context.url, timelineCompactionsParam, z.literal("1")) === "1";
        const finished = param(context.url, timelineFinishedParam, z.enum(["0", "1"])) === "1";
        if (context.selection.scope.kind === "experiments") {
          if (finished)
            throw new HttpError(
              400,
              "invalid_parameter",
              `Use ${timelineFinishedParam}=1 only with an issue scope.`
            );
          return withPage(
            model,
            context,
            experimentPosition,
            [],
            (page) => {
              const read = new TimelineRead(model, page.read);
              const groups = read.experiments(page.after, pageSize + 1);
              const measures = read.issueMeasures(groups.slice(0, pageSize).map(({ key }) => key));
              const rows = page.page(
                groups,
                ({ effort, key }) => [effort, key],
                ({ key }) => ({
                  id: key,
                  ...(measures.get(key) ?? read.emptyMeasures()),
                  marks: [],
                })
              );
              const empty = { rows: [], next: null };
              // The totals and the density do not change between pages: only the first has them.
              if (page.after !== null)
                return { receipt: read.receipt, issues: empty, experiments: rows };
              const { totals, buckets: density } = read.totals(true);
              return {
                receipt: read.coverage(),
                totals,
                density,
                bucketMs: read.bucketMs,
                issues: empty,
                experiments: rows,
              };
            },
            generation,
            // The rows are ordered by effort, which comes from the prepared rows where they
            // cover the window: a page after a part lands is a page of another order.
            { name: timelineSurface }
          );
        }
        return withPage(
          model,
          context,
          issuePosition,
          finished ? [timelineFinishedParam] : [],
          (page) => {
            const read = new TimelineRead(model, page.read);
            const issues = read.issues(page.after, pageSize + 1, finished);
            const keys = issues.slice(0, pageSize).map(({ key }) => key);
            const issueMeasures = read.issueMeasures(keys);
            const events = new Map<string, { bucket: number; kind: string }[]>();
            for (const { key, bucket, kind } of read.issueMarks(keys)) {
              const existing = events.get(key);
              if (existing) existing.push({ bucket, kind });
              else events.set(key, [{ bucket, kind }]);
            }
            // A lane draws one mark per bucket, so only that mark is sent; the inspector reads
            // every event of a bucket from `/api/timeline/markers`.
            const marks = new Map([...events].map(([key, list]) => [key, laneMarks(list)]));
            const rows = page.page(
              issues,
              ({ effort, key }) => [effort, key],
              ({ key, title, status }) => ({
                key,
                title,
                status,
                ...(issueMeasures.get(key) ?? read.emptyMeasures()),
                marks: marks.get(key) ?? [],
                href: dispatchOrigin
                  ? new URL(`/issues/${encodeURIComponent(key)}`, dispatchOrigin).href
                  : `dispatch://${key}`,
              })
            );
            // The totals and the density do not change between pages: only the first has them.
            if (page.after !== null || finished) return { receipt: read.receipt, issues: rows };
            const { totals, buckets: density } = read.totals(true);
            return {
              receipt: read.coverage(),
              totals,
              density,
              bucketMs: read.bucketMs,
              issues: rows,
              finishedIssues: read.finishedIssues(),
              ...(compactions && { recordedCompactions: read.recordedCompactions() }),
            };
          },
          generation,
          { name: timelineSurface }
        );
      },
    }),
    defineRoute({
      path: "/api/timeline/roles",
      experiments: true,
      schema: rolesSchema,
      summary:
        "Read an issue's roles in the selected scope, by active effort in the window, highest first, then by name. `roles` holds one page of them and `total` counts them all; each role row and `issueHours` measure all of their sessions.",
      parameters: [...issueParameters, cursorParameter],
      handle(context) {
        const issue = groupKey(context);
        return withPage(
          model,
          context,
          rolePosition,
          [issue],
          (page) => {
            const read = new TimelineRead(model, page.read);
            read.checkIssue(issue);
            const { roles, total, issueHours } = read.roles(issue, page.after, pageSize + 1);
            return {
              receipt: read.coverage({ issue }),
              roles: page.page(
                roles,
                ({ effort, role }) => [effort, role],
                ({ effort: _, ...row }) => row
              ),
              total,
              ...(issueHours && { issueHours }),
            };
          },
          param(context.url, "generation", identifier, true)
        );
      },
    }),
    defineRoute({
      path: "/api/timeline/sessions",
      experiments: true,
      schema: sessionsSchema,
      summary: "Read one role’s sessions for an issue.",
      parameters: [
        ...issueParameters,
        { name: "role", required: true, description: "The role from the issue expansion." },
        cursorParameter,
      ],
      handle(context) {
        const issue = groupKey(context);
        const role = param(context.url, "role", identifier, true);
        return withPage(
          model,
          context,
          sessionPosition,
          [issue, role],
          (page) => {
            const read = new TimelineRead(model, page.read);
            read.checkIssue(issue);
            const sessions = read.sessions(issue, role, page.after, pageSize + 1);
            if (sessions.length === 0 && page.after === null)
              throw new HttpError(
                404,
                "role_not_in_scope",
                "The role is not in this issue and window."
              );
            const listed = sessions.slice(0, pageSize);
            const measures = read.sessionMeasures(issue, listed);
            const compactions =
              context.selection.scope.kind === "experiments"
                ? undefined
                : read.sessionCompactions(issue, listed);
            return {
              receipt: read.coverage({ issue, role }),
              sessions: page.page(
                sessions,
                ({ startedAt, host, sessionId }) => [startedAt, host, sessionId],
                (row) => {
                  const key = JSON.stringify([row.host, row.sessionId]);
                  const metrics = measures.get(key);
                  if (metrics === undefined)
                    throw new Error("Metrics missing for a selected session.");
                  const { buckets, timeByState, timeByPart, partialWorkSessions, activityThrough } =
                    metrics;
                  const cutCoverage = readSessionCutCoverage(
                    model.db,
                    page.read.receipt.generation,
                    row.host,
                    row.sessionId
                  );
                  return {
                    ...row,
                    ...(cutCoverage && { cutCoverage }),
                    ...(compactions && { compactions: compactions.get(key) ?? [] }),
                    startedAt: iso(row.startedAt),
                    endedAt: iso(row.endedAt),
                    evidence: sessionRowSchema.shape.evidence.parse(JSON.parse(row.evidence)),
                    buckets,
                    timeByState,
                    timeByPart,
                    partialWorkSessions,
                    activityThrough,
                  };
                }
              ),
            };
          },
          param(context.url, "generation", identifier, true)
        );
      },
    }),
    defineRoute({
      path: "/api/timeline/markers",
      experiments: true,
      schema: markersSchema,
      summary:
        "Read the events of an issue or one of its sessions, newest first, each with its author when the record names one.",
      parameters: markerParameters,
      handle(context) {
        if (context.selection.scope.kind === "experiments")
          throw new HttpError(
            404,
            "markers_unavailable",
            "Issue markers are not available for experiments. Read the session transcript."
          );
        const issue = param(context.url, "issue", issueKeySchema, true);
        const host = param(context.url, "host", identifier);
        const session = param(context.url, "session", identifier);
        const includeVisibility = param(context.url, "visibilityRevision", z.literal("1")) === "1";
        const filter = markerFilter.parse(
          param(context.url, markerFilterParam, markerFilter) ?? "all"
        );
        if ((host === undefined) !== (session === undefined))
          throw new HttpError(400, "invalid_session", "Supply host and session together.");
        return withPage(
          model,
          context,
          timePosition,
          host === undefined || session === undefined
            ? [issue, filter]
            : [issue, host, session, filter],
          (page) => {
            const read = new TimelineRead(model, page.read, issue);
            read.checkIssue(issue);
            if (host !== undefined && session !== undefined)
              read.checkSession(issue, host, session);
            return {
              ...(includeVisibility && { visibilityRevision: read.visibilityRevision }),
              receipt: read.coverage(
                host === undefined || session === undefined
                  ? { issue }
                  : { issue, host, sessionId: session }
              ),
              markers: page.page(
                read.markers(
                  issue,
                  host ?? null,
                  session ?? null,
                  page.after,
                  pageSize + 1,
                  filter
                ),
                ({ at, id }) => [at, id],
                (row) => ({ ...row, at: iso(row.at) })
              ),
            };
          },
          param(context.url, "generation", identifier, true)
        );
      },
    }),
    defineRoute({
      path: "/api/timeline/transcript",
      experiments: true,
      readsStore: true,
      schema: transcriptSchema,
      summary: "Read recorded entries for a scoped session.",
      parameters: transcriptParameters,
      handle: withReplicaScope(async (context: RouteContext) => {
        const {
          host,
          session,
          receipt,
          from,
          to,
          observedAt,
          after: position,
          page,
        } = transcriptRequest(context);
        const after = position === null ? null : { at: position[0], id: position[1] };
        const { signal } = context;
        try {
          await sources.proveReplica?.(signal);
          const rows = await sources.transcript(
            host,
            session,
            from,
            to,
            after,
            pageSize + 1,
            signal,
            observedAt
          );
          await sources.proveReplica?.(signal);
          if (model.current()?.id !== receipt.generation) throw staleGeneration();
          const coverage = replicaStatusCoverage();
          return {
            receipt: coverage.length
              ? { ...receipt, coverage: [...receipt.coverage, ...coverage] }
              : receipt,
            entries: page(
              rows,
              ({ at, id }) => [at, id],
              (row) => ({ ...row, at: iso(row.at) })
            ),
          };
        } catch (error) {
          if (error instanceof TranscriptObservationError)
            throw new HttpError(409, "stale_generation", error.message);
          if (error instanceof ReplicaCutError)
            throw new HttpError(
              503,
              "unavailable",
              `The transcript read is held. The replica check reported ${error.reason}.`,
              error.retryable ? 2 : undefined
            );
          throw error;
        }
      }, "timelineTranscript"),
    }),
    ...(store
      ? [
          skillsRoute(model, store),
          skillsRoute(model, store, true),
          workflowSkillsRoute(model, store),
          defineRoute({
            path: "/api/timeline/subagents",
            experiments: true,
            readsStore: true,
            schema: subagentsSchema,
            summary:
              "Count the selected session's direct subagents in each bucket of the Timeline's density grid, and in the window. `buckets` and `sessions` are null, with `reason`, when Activity cannot prove the subagents or their spans at the generation's cutoff.",
            parameters: sessionParameters,
            handle: (context) => readSubagents(model, store, context, sessionTarget(context)),
          }),
        ]
      : []),
  ];
}
