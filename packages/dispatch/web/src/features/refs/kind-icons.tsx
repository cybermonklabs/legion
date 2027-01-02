import { Sign, type SignProps } from "@legion/design/forms";
import type { ReactNode } from "react";

import { useTooltips } from "../../components/tooltips";
import { REF_PICKER_KIND_NAMES, type RefPickerRow } from "./ref-picker";

const BLOCK = { path: "M3 2v12M6 4h7M6 8h7M6 12h4" };

const SIGNS = {
  agent: "agent",
  ask: "question",
  "ask-part": BLOCK,
  check: "check",
  comment: "comment",
  "comment-block": BLOCK,
  component: "component",
  date: { path: "M2 3.5h12v10H2ZM5 2v3M11 2v3M2 7.5h12" },
  document: "document",
  "document-block": BLOCK,
  issue: "issue",
  message: "message",
  "message-block": BLOCK,
  person: "author-person",
  requirement: "requirement",
  role: "plan-role",
} as const satisfies Readonly<Record<RefPickerRow["kind"], SignProps["sign"]>>;

export function RefKindIcon({ kind }: { kind: RefPickerRow["kind"] }): ReactNode {
  const tooltips = useTooltips();
  const words = kind === "date" ? "Date" : REF_PICKER_KIND_NAMES[kind];
  return (
    <span aria-hidden="true" className="shrink-0" title={tooltips ? words : undefined}>
      <Sign className="size-4" sign={SIGNS[kind]} />
    </span>
  );
}
