import type { IssueChild } from "../../api/types";

type ChildBlockers = Partial<Pick<IssueChild, "blockers" | "needs">>;

export function openChildBlockers(
  child: ChildBlockers
): readonly { key: string; status?: string; title?: string }[] {
  return child.blockers === undefined
    ? (child.needs ?? []).map((key) => ({ key }))
    : child.blockers.filter(({ status }) => status !== "done");
}
