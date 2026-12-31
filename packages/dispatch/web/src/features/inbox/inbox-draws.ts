import type { ReadState } from "../../api/page-error";

export type InboxDraws = "skeleton" | "error" | "reading" | "failed" | "rows";

interface InboxReadsNow {
  readonly anyAnswered: boolean;
  readonly anyListEnded: boolean;
  readonly choosing: boolean;
  readonly done: boolean;
  readonly shown: ReadState["kind"];
}

export function inboxDraws({
  anyAnswered,
  anyListEnded,
  choosing,
  done,
  shown,
}: InboxReadsNow): InboxDraws {
  if (shown === "refused") return "error";
  if (!anyListEnded) return "skeleton";
  if (shown === "failed" && !anyAnswered) return "error";
  if (done) return "rows";
  if (shown === "failed") return "failed";
  return choosing ? "reading" : "rows";
}
