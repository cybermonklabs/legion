import { experimentIdSchema, issueKeySchema } from "../../../shared/contract";
import type { Target } from "../surfaces/timeline/inspector";

export type DetailGroup = { kind: "issue"; key: string } | { kind: "experiment"; id: string };

export type DetailTarget =
  | { kind: "group"; group: DetailGroup }
  | { kind: "role"; group: DetailGroup; role: string }
  | { kind: "session"; group: DetailGroup; role: string; host: string; session: string };

export const detailParameter = "detail";

const shapes = [
  { prefix: "issue", kind: "group", group: "issue", parts: 1 },
  { prefix: "experiment", kind: "group", group: "experiment", parts: 1 },
  { prefix: "role", kind: "role", group: "issue", parts: 2 },
  { prefix: "experiment-role", kind: "role", group: "experiment", parts: 2 },
  { prefix: "session", kind: "session", group: "issue", parts: 4 },
  { prefix: "experiment-session", kind: "session", group: "experiment", parts: 4 },
] as const;

export function detailValue(target: DetailTarget): string {
  const { group } = target;
  const shape = shapes.find(
    ({ kind, group: named }) => kind === target.kind && named === group.kind
  );
  if (shape === undefined) throw new Error("Activity has no address for this detail.");
  const parts = [group.kind === "issue" ? group.key : group.id];
  if (target.kind !== "group") parts.push(target.role);
  if (target.kind === "session") parts.push(target.host, target.session);
  return [shape.prefix, ...parts.map(encodeURIComponent)].join(":");
}

export function detailTarget(value: string): DetailTarget | null {
  const [prefix, ...encoded] = value.split(":");
  const shape = shapes.find((known) => known.prefix === prefix);
  if (shape === undefined || encoded.length !== shape.parts) return null;
  const parts = encoded.map((part) => {
    try {
      return decodeURIComponent(part);
    } catch {
      return "";
    }
  });
  const [key = "", role = "", host = "", session = ""] = parts;
  if (parts.some((part) => part === "")) return null;
  const schema = shape.group === "issue" ? issueKeySchema : experimentIdSchema;
  if (!schema.safeParse(key).success) return null;
  const group: DetailGroup =
    shape.group === "issue" ? { kind: "issue", key } : { kind: "experiment", id: key };
  if (shape.kind === "group") return { kind: "group", group };
  if (shape.kind === "role") return { kind: "role", group, role };
  return { kind: "session", group, role, host, session };
}

export function detailOfTarget(target: Target): DetailTarget {
  const { group } = target;
  const named: DetailGroup =
    group.kind === "issue"
      ? { kind: "issue", key: group.key }
      : { kind: "experiment", id: group.key };
  if (target.kind === "group") return { kind: "group", group: named };
  if (target.kind === "role") return { kind: "role", group: named, role: target.role.role };
  return {
    kind: "session",
    group: named,
    role: target.role.role,
    host: target.session.host,
    session: target.session.sessionId,
  };
}
