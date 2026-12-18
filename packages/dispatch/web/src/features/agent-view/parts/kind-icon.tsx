import type { AgentStreamToolKind } from "@legion/contracts";
import type { ReactNode } from "react";

/** Each kind's glyph, drawn on a 16-unit box in the text's colour, in place of the lucide-react
 *  icons the copied elements use. */
const GLYPHS: Readonly<Record<AgentStreamToolKind, ReactNode>> = {
  edit: <path d="M10.5 2.5l3 3L6 13H3v-3z" />,
  execute: (
    <>
      <path d="M3 4l4 4-4 4" />
      <path d="M8.5 12H13" />
    </>
  ),
  fetch: (
    <>
      <circle cx="8" cy="8" r="6" />
      <path d="M2 8h12M8 2c2.5 2.5 2.5 9.5 0 12M8 2c-2.5 2.5-2.5 9.5 0 12" />
    </>
  ),
  other: (
    <>
      <path d="M3 5h10M3 11h10" />
      <circle cx="6" cy="5" r="1.5" />
      <circle cx="10" cy="11" r="1.5" />
    </>
  ),
  plan: (
    <>
      <path d="M3 4l1.5 1.5L7 3M3 10l1.5 1.5L7 9" />
      <path d="M9 4.5h4M9 10.5h4" />
    </>
  ),
  question: (
    <>
      <circle cx="8" cy="8" r="6" />
      <path d="M6.5 6.5a1.5 1.5 0 1 1 2 1.4c-.6.3-.5.7-.5 1.1M8 11.25v.01" />
    </>
  ),
  read: (
    <>
      <path d="M4 2h5l3 3v9H4z" />
      <path d="M9 2v3h3" />
    </>
  ),
  search: (
    <>
      <circle cx="7" cy="7" r="4" />
      <path d="M10 10l3.5 3.5" />
    </>
  ),
  subagent: (
    <>
      <circle cx="4" cy="3.5" r="1.5" />
      <circle cx="4" cy="12.5" r="1.5" />
      <circle cx="12" cy="8" r="1.5" />
      <path d="M4 5v6M4 6c0 2 2 2 6.5 2" />
    </>
  ),
};

/** The glyph of a call's kind; a call with no kind, from an older publisher, draws `other`'s. */
export function KindIcon({ kind }: { kind: AgentStreamToolKind | undefined }): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="h-4 w-4 shrink-0"
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      {GLYPHS[kind ?? "other"]}
    </svg>
  );
}
