import { z } from "zod";

export const projectKeySchema = z.string().regex(/^[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)*$/);
export const issueKeySchema = z.string().regex(/^[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)*-[1-9]\d*$/);
export const timestampSchema = z.iso.datetime();
export const scopeSchema = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("roots"), roots: z.array(issueKeySchema).min(1) }),
  z.strictObject({ kind: z.literal("project"), project: projectKeySchema }),
  z.strictObject({ kind: z.literal("all") }),
]);
export const windowSchema = z
  .strictObject({ from: timestampSchema, to: timestampSchema })
  .refine(({ from, to }) => Date.parse(from) < Date.parse(to));
export const selectionSchema = z.strictObject({ scope: scopeSchema, window: windowSchema });
export const coverageSchema = z.strictObject({
  source: z.string().min(1),
  host: z.string().min(1).nullable(),
  through: timestampSchema.nullable(),
  state: z.enum(["complete", "partial", "unknown"]),
  detail: z.string().min(1).nullable(),
  classifierVersions: z.array(z.string().min(1)).optional(),
});
export const receiptSchema = selectionSchema.safeExtend({
  label: z.string().min(1),
  generation: z.string().min(1),
  publishedAt: timestampSchema,
  coverage: z.array(coverageSchema).min(1),
  refreshError: z.string().min(1).nullable(),
});
export const errorSchema = z.strictObject({
  error: z.strictObject({ code: z.string().min(1), message: z.string().min(1) }),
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

export class SelectionError extends Error {}

function single(search: URLSearchParams, field: string) {
  const values = search.getAll(field);
  if (values.length > 1) throw new SelectionError(`Use one ${field} value.`);
  return values[0];
}

export function selectionFrom(search: URLSearchParams, now: number = Date.now()): Selection {
  const root = single(search, "root");
  const related = search.getAll("related");
  const project = single(search, "project");
  const mode = single(search, "scope");
  if (
    (mode !== undefined && mode !== "all") ||
    (root !== undefined && (project !== undefined || mode !== undefined)) ||
    (project !== undefined && mode !== undefined) ||
    (related.length > 0 && root === undefined)
  ) {
    throw new SelectionError("Choose a root set, a project, or all projects.");
  }
  const scope = scopeSchema.safeParse(
    root !== undefined
      ? { kind: "roots", roots: [...new Set([root, ...related])] }
      : project !== undefined
        ? { kind: "project", project }
        : { kind: "all" }
  );
  if (!scope.success) throw new SelectionError("Use valid issue and project keys.");

  const from = single(search, "from");
  const to = single(search, "to");
  const hours = single(search, "hours");
  if (
    (from === undefined) !== (to === undefined) ||
    (hours !== undefined && (from !== undefined || (hours !== "24" && hours !== "168")))
  ) {
    throw new SelectionError("Use a 24-hour or 7-day window, or supply both UTC bounds.");
  }
  const result = windowSchema.safeParse(
    from === undefined
      ? {
          from: new Date(now - (hours === "168" ? 168 : 24) * 3_600_000).toISOString(),
          to: new Date(now).toISOString(),
        }
      : { from, to }
  );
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
  const params = new URLSearchParams(window);
  if (scope.kind === "roots") {
    const [root, ...related] = scope.roots;
    if (!root) throw new SelectionError("Supply at least one root issue.");
    params.set("root", root);
    for (const key of related) params.append("related", key);
  } else if (scope.kind === "project") params.set("project", scope.project);
  else params.set("scope", "all");
  return params;
}
