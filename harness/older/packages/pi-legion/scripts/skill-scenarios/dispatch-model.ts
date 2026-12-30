import { issueFields } from "@legion/contracts";
import { isJson, type Json, text } from "./replay-values";

export function modelString(value: Json, member: string, of: string, model: string): string {
  const held = text(value[member]);
  if (held === undefined)
    throw new Error(`${of} names no ${member} as a string, which Dispatch's ${model} always names`);
  return held;
}

export function modelInteger(value: Json, member: string, of: string, model: string): number {
  const held = value[member];
  if (typeof held !== "number" || !Number.isInteger(held))
    throw new Error(
      `${of} names no ${member} as an integer, which Dispatch's ${model} always names`
    );
  return held;
}

export function progressWith(key: string, issue: Json, filed: readonly Json[]): Json {
  const progress = issue.progress;
  if (!isJson(progress))
    throw new Error(
      `the read of issue ${key} names no progress, which Dispatch's model.IssueProgress always is on an issue read`
    );
  const counted = progress.children;
  if (counted !== null && !isJson(counted))
    throw new Error(
      `the progress of issue ${key} names its children as neither null nor a count, one of which Dispatch's model.IssueProgress always names`
    );
  const of = `the count of children in the progress of issue ${key}`;
  const done = counted === null ? 0 : modelInteger(counted, "done", of, "model.ProgressCount");
  const total = counted === null ? 0 : modelInteger(counted, "total", of, "model.ProgressCount");
  return {
    ...progress,
    children: {
      done: done + filed.filter((child) => child.status === "done").length,
      total: total + filed.length,
    },
  };
}

export function artifactSlug(name: string): string {
  return name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");
}

const ROLE_SLUGS: Readonly<Record<string, string>> = Object.assign(Object.create(null), {
  "plan-md": "plan",
  "verification-md": "verification",
});

export function rolePlayed(artifact: Json): string {
  return text(artifact.role) || ROLE_SLUGS[text(artifact.slug) ?? ""] || "";
}

export const ROLE_MEMBERS: Readonly<Record<string, string>> = Object.assign(Object.create(null), {
  plan: "plan_artifact_id",
  verification: "verification_artifact_id",
  decisions: "decisions_artifact_id",
});

export const ISSUE_MEMBERS = Object.keys(issueFields);

export const OMITTED_ISSUE_MEMBERS: ReadonlySet<string> = new Set(
  Object.entries(issueFields)
    .filter(([, field]) => field.safeParse(undefined).success && !field.safeParse(null).success)
    .map(([member]) => member)
);
