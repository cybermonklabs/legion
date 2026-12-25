import { z } from "zod";
import { type Selection, selectionParams } from "./contract";

export const timelinePagePath = "/timeline";
const fields = {
  group: "group",
  role: "role",
  host: "host",
  session: "session",
  tab: "tab",
} as const;
export const timelineLinkParameterNames = Object.values(fields);

export const timelineSessionTargetSchema = z.strictObject({
  group: z.string().min(1),
  role: z.string().min(1).nullable(),
  host: z.string().min(1),
  session: z.string().min(1),
});
export type TimelineSessionTarget = z.infer<typeof timelineSessionTargetSchema>;
export type TimelineLinkTab = "summary" | "transcript";

export function encodeTimelineLink(
  selection: Selection,
  target: TimelineSessionTarget,
  tab?: TimelineLinkTab
): string {
  const search = selectionParams(selection);
  search.set(fields.group, target.group);
  if (target.role !== null) search.set(fields.role, target.role);
  search.set(fields.host, target.host);
  search.set(fields.session, target.session);
  if (tab !== undefined) search.set(fields.tab, tab);
  return `${timelinePagePath}?${search}`;
}

export function decodeTimelineLink(search: URLSearchParams): {
  group: string;
  role: string | null;
  host: string | null;
  session: string | null;
  tab: TimelineLinkTab;
} | null {
  const group = search.get(fields.group);
  const host = search.get(fields.host);
  const session = search.get(fields.session);
  if (!group || ((host !== null || session !== null) && (!host || !session))) return null;
  return {
    group,
    role: search.get(fields.role),
    host,
    session,
    tab: search.get(fields.tab) === "summary" ? "summary" : "transcript",
  };
}
