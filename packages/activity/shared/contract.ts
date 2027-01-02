import { z } from "zod";
import { experimentIdRule } from "./experiment-label";

export const projectKeySchema = z.string().regex(/^[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)*$/);
export const issueKeySchema = z.string().regex(/^[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)*-[1-9]\d*$/);
export const experimentIdSchema = z.string().regex(/^[A-Za-z0-9][A-Za-z0-9_-]*$/);
export const timestampSchema = z.iso.datetime();
export const scopeSchema = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("roots"), roots: z.array(issueKeySchema).min(1) }),
  z.strictObject({ kind: z.literal("project"), project: projectKeySchema }),
  z.strictObject({ kind: z.literal("all") }),
  z.strictObject({ kind: z.literal("experiments"), ids: z.array(experimentIdSchema).min(1) }),
  // A project's experiment label: its sessions are the ties of the project's issues that carry it.
  z.strictObject({
    kind: z.literal("label"),
    project: projectKeySchema,
    label: z.string().regex(new RegExp(`^experiment:${experimentIdRule.source.slice(1)}`)),
  }),
]);
export const windowSchema = z
  .strictObject({ from: timestampSchema, to: timestampSchema })
  .refine(({ from, to }) => Date.parse(from) < Date.parse(to));
const rollingWindowSchema = z.strictObject({ hours: z.literal([24, 168]) });
export const selectionSchema = z.strictObject({
  scope: scopeSchema,
  window: z.union([windowSchema, rollingWindowSchema]),
});
export const workRemeasurementSource = "work being measured again";
export const workComparisonSource = "work comparison";
export const workNotMeasuredSource = "work not measured yet";
/** The coverage line for the new members that a capped refresh holds back for a later one. */
export const sessionsBeingAddedSource = "sessions being added";
/**
 * The coverage line for the experiment members that only the store's span view names. It is always
 * partial; its detail says why, such as a missing view after a store restore.
 */
export const spanMembershipSource = "experiment membership from spans";

export const sessionInvalidationTable = "events.session_invalidations";

export const eventReplicaStatusSources: readonly string[] = [
  "events.dispatch_events",
  "events.github_deliveries",
  "events.ci_runs",
  "events.ci_jobs",
  "events.ci_markers",
  "events.issue_facts",
  "events.issue_timeline_rows",
  "events.project_visibility",
  "events.project_visibility_ranked",
  sessionInvalidationTable,
  "events.tool_call_days",
];

export const replicaStatusUnavailable = "Replica status unavailable. Results may be incomplete.";

/**
 * Why the time of an experiment's sessions is not known while the refresh could not read the
 * store's session invalidations (`sessionInvalidationTable`): the read may have missed one.
 */
export const sessionInvalidationsUnavailable =
  "the store's session invalidations were unavailable, and a missed invalidation means a session's rows may have changed after the read";

export const issueTimelineVisibilitySource = "issue timeline visibility";
export const observationUtcCoverageSource = "observation UTC";

const sessionTranscriptTables = [
  "transcripts.loads",
  "transcripts.resets",
  "transcripts.messages",
  "transcripts.tool_calls",
];
const skillSessionTables = [
  ...sessionTranscriptTables,
  "transcripts.load_starts",
  "transcripts.sessions",
  "events.issue_sessions",
  "events.session_batches",
];
const sessionInvalidationStatus = [sessionInvalidationTable];

export const sessionReplicaProofTables = {
  skillReads: { required: skillSessionTables, extra: sessionInvalidationStatus },
  skillOffers: {
    required: skillSessionTables,
    extra: [...sessionInvalidationStatus, "transcripts.system_prompts"],
  },
  timelineTranscript: {
    required: ["transcripts.load_starts", ...sessionTranscriptTables],
    extra: sessionInvalidationStatus,
  },
};

/** Receipt sources for approximate, held or unknown session rows at the cut. */
export const sessionCutCoverageSources: readonly string[] = [
  "approximate session rows",
  "sessions unknown at the cut",
  "sessions loading",
  "sessions replaced after the cut",
  "sessions with no session row",
  "session membership uncertain at the cut",
];

/** Data at the cut for a session whose values are incomplete or from an earlier generation. */
export const sessionCutCoverageSchema = z.strictObject({
  state: z.enum(["approximate", "held", "unknown"]),
  detail: z.string().min(1),
});

export const coverageSchema = z.strictObject({
  source: z.string().min(1),
  host: z.string().min(1).nullable(),
  through: timestampSchema.nullable(),
  state: z.enum(["complete", "partial", "unknown"]),
  detail: z.string().min(1).nullable(),
  code: z.enum(["no_coverage_record", "utc_unbound", "visibility_proof_lost"]).optional(),
  classifierVersions: z.array(z.string().min(1)).optional(),
});
export const receiptSchema = selectionSchema.safeExtend({
  window: windowSchema,
  label: z.string().min(1),
  generation: z.string().min(1),
  publishedAt: timestampSchema,
  coverage: z.array(coverageSchema).min(1),
  // How the response counts each session's work, as plain text for a person to read.
  workRule: z.string().min(1).optional(),
  refreshError: z.string().min(1).nullable(),
  // The exclusive end of the generation's read window. A rolling
  // refresh moves it to the refresh's start; a fixed replay keeps it, also days before
  // `publishedAt`. It is not `window.to` (the selection's end), and a source's coverage can end
  // earlier.
  dataThrough: timestampSchema.optional(),
  // How old the data may get in normal running, in seconds after the data's end: `dataThrough`,
  // or `surfaceData.dataFrom` when a surface page shows data older than the generation.
  ageLimitSeconds: z.number().int().positive().optional(),
  // A surface page's own data, when it is not from this generation or is still loading earlier
  // days: `dataFrom` and `reason` say from when and why (`dataFrom` is null when the surface has
  // no data yet); `completeFrom` is the exact UTC time from which the data is complete.
  surfaceData: z
    .strictObject({
      dataFrom: timestampSchema.nullable(),
      reason: z.string().min(1).nullable(),
      completeFrom: timestampSchema.nullable(),
      historyError: z.string().min(1).optional(),
    })
    .optional(),
});
export const errorSchema = z.strictObject({
  error: z.strictObject({
    code: z.string().min(1),
    message: z.string().min(1),
    field: z.string().optional(),
  }),
});
export const pageSize = 50;
export function pageSchema<T extends z.ZodType>(row: T) {
  return z.strictObject({ rows: z.array(row).max(pageSize), next: z.string().min(1).nullable() });
}

export type Scope = z.infer<typeof scopeSchema>;
export type Window = z.infer<typeof windowSchema>;
export type Selection = z.infer<typeof selectionSchema>;
export type Receipt = z.infer<typeof receiptSchema>;
export type Coverage = z.infer<typeof coverageSchema>;
export type ApiError = z.infer<typeof errorSchema>;
export type Page<T> = { rows: T[]; next: string | null };

export function replicaStatusCoverageFor(
  coverage: readonly Coverage[],
  proof: keyof typeof sessionReplicaProofTables
) {
  const { required, extra } = sessionReplicaProofTables[proof];
  return coverage.filter(
    ({ source, state, detail }) =>
      state === "unknown" &&
      detail === replicaStatusUnavailable &&
      (required.includes(source) || extra.includes(source))
  );
}

export class SelectionError extends Error {
  constructor(
    message: string,
    readonly field?: string
  ) {
    super(message);
  }
}

export const selectionParameters = [
  { name: "root", description: "The first root issue key." },
  { name: "related", description: "Additional root issue keys. Repeat for each key." },
  { name: "project", description: "A project key. Do not combine it with root or scope." },
  {
    name: "scope",
    description: "Set to all to select all projects. This is the default if no scope is set.",
  },
  {
    name: "experiment",
    description:
      "An experiment ID, repeated for a set, or one project label as <KEY>/experiment:<id>. Do not combine with issue or project selectors.",
  },
  {
    name: "hours",
    description: "24 or 168 hours ending at the current generation's data cut. The default is 24.",
  },
  { name: "from", description: "The inclusive start time in UTC. Supply to as well." },
  { name: "to", description: "The exclusive end time in UTC. Supply from as well." },
] as const;
const selectionParameterNames = new Set<string>(selectionParameters.map(({ name }) => name));

function single(search: URLSearchParams, field: string) {
  const values = search.getAll(field);
  if (values.length > 1) throw new SelectionError(`Use one ${field} value.`);
  return values[0];
}

export function selectionFrom(
  search: URLSearchParams,
  additionalParameters?: readonly { name: string }[]
): Selection {
  for (const field of search.keys()) {
    if (
      !selectionParameterNames.has(field) &&
      !additionalParameters?.some(({ name }) => name === field)
    ) {
      throw new SelectionError("Remove the unsupported query parameter.", field);
    }
  }
  const root = single(search, "root");
  const related = search.getAll("related");
  const project = single(search, "project");
  const mode = single(search, "scope");
  const experiments = search.getAll("experiment");
  if (mode !== undefined && mode !== "all") {
    throw new SelectionError("Use scope=all to select all projects.", "scope");
  }
  if (
    (root !== undefined && (project !== undefined || mode !== undefined)) ||
    (project !== undefined && mode !== undefined) ||
    (experiments.length > 0 &&
      (root !== undefined || project !== undefined || mode !== undefined)) ||
    (related.length > 0 && root === undefined)
  ) {
    throw new SelectionError(
      "Choose one scope: root issues, a project, all projects, or experiments."
    );
  }
  const scope = scopeSchema.safeParse(
    root !== undefined
      ? { kind: "roots", roots: [...new Set([root, ...related])] }
      : project !== undefined
        ? { kind: "project", project }
        : experiments.length > 0
          ? experimentScopeOf(experiments)
          : { kind: "all" }
  );
  if (!scope.success) throw new SelectionError("Use valid scope identifiers.");

  const from = single(search, "from");
  const to = single(search, "to");
  const hours = single(search, "hours");
  if (
    (from === undefined) !== (to === undefined) ||
    (hours !== undefined && (from !== undefined || (hours !== "24" && hours !== "168")))
  ) {
    throw new SelectionError("Use a 24-hour or 7-day window, or supply both UTC bounds.");
  }
  if (from === undefined)
    return { scope: scope.data, window: { hours: hours === "168" ? 168 : 24 } };
  const result = windowSchema.safeParse({ from, to });
  if (!result.success)
    throw new SelectionError("Use a start time before the end time. Set both times in UTC.");
  return {
    scope: scope.data,
    window: {
      from: new Date(result.data.from).toISOString(),
      to: new Date(result.data.to).toISOString(),
    },
  };
}

export function selectionParams({ scope, window }: Selection): URLSearchParams {
  const params = new URLSearchParams("hours" in window ? { hours: String(window.hours) } : window);
  if (scope.kind === "roots") {
    const [root, ...related] = scope.roots;
    if (!root) throw new SelectionError("Supply at least one root issue.");
    params.set("root", root);
    for (const key of related) params.append("related", key);
  } else if (scope.kind === "experiments") {
    if (scope.ids.length === 0)
      throw new SelectionError("Supply at least one experiment identifier.");
    for (const id of new Set(scope.ids)) params.append("experiment", id);
  } else if (scope.kind === "project") params.set("project", scope.project);
  else if (scope.kind === "label")
    params.set("experiment", experimentLabelKey(scope.project, scope.label));
  else params.set("scope", "all");
  return params;
}

/**
 * The key of a project's experiment label, `<KEY>/experiment:<id>`: the selection's `experiment`
 * value and the experiment membership rows' ID of that label. No experiment ID has this form.
 */
export function experimentLabelKey(project: string, label: string): string {
  return `${project}/${label}`;
}

/**
 * The scope that `experiment` values select: one `<KEY>/experiment:<id>` value is that project's
 * label (`experimentLabelKey`), any other values are experiment IDs. A slash in one of several
 * values fails the experiment ID rule, so a set never names a label. The scope is not validated.
 */
export function experimentScopeOf(values: readonly string[]): Scope {
  const [, project, label] = (values.length === 1 && values[0]?.match(/^([^/]*)\/(.*)$/s)) || [];
  return project !== undefined && label !== undefined
    ? { kind: "label", project, label }
    : { kind: "experiments", ids: [...new Set(values)] };
}
