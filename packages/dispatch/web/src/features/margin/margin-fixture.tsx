import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";
import { useNavigate } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import type { Artifact, Ask, Comment, IssueDetails } from "../../api/types";
import { addressPath } from "../../lib/page-address";
import { buildIssuePath } from "../refs/page-routes";
import { documentItemPath } from "../refs/routes";
import { KEEPS_DETAILS_ATTRIBUTE } from "./Margin";
import { type DocumentBridge, useMargin } from "./margin-context";

export const specArtifact: Artifact = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  project: "CORE",
  kind: "doc",
  name: "spec.md",
  primary: true,
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [
    {
      authors: [],
      created_at: "2026-09-09T00:00:00Z",
      named: false,
      number: 1,
      size: 40,
      summary: null,
    },
  ],
};

export const issue: IssueDetails = {
  route_status: null,
  route_holder: null,
  route_status_reason: null,
  holder_state: null,
  last_seen: null,
  takeable_at: null,
  advances: [],
  advances_revision: 0,
  artifacts: [specArtifact],
  children: [],
  closed_at: null,
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  design_gates: [],
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 1,
  number: 1,
  parent: null,
  blocked_by: [],
  needs: [],
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  primary_artifact_id: "artifact-1",
  project: "CORE",
  referenced_by_count: null,
  plan_artifact_id: "",
  decisions_artifact_id: "",
  verification_artifact_id: "",
  route: null,
  repo: null,
  resolved_repo: null,
  status: "open",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  rank: "U",
  title: "Review the spec",
  open_asks: [],
  progress: { tasks: null, children: null },
  updated_at: "2026-09-09T00:00:00Z",
};

export const comment: Comment = {
  anchor: {
    artifact_id: "artifact-1",
    block_id: null,
    mark_id: "m-1",
    orphaned: false,
    quote: "brown",
    version: 1,
  },
  author: { id: "alice", kind: "user" },
  body: "why?",
  created_at: "2026-09-09T00:00:00Z",
  id: "comment-1",
  ask_id: null,
  turn: null,
  issue_key: "CORE-1",
  reply_to: null,
  resolved: false,
  resolved_by: null,
  resolved_at: null,
  edited_at: null,
  suggestion: null,
  ...commentDeliveryFields(),
};

export const anchoredAsk: Ask = {
  anchor: {
    artifact_id: "artifact-1",
    block_id: null,
    mark_id: "m-2",
    orphaned: false,
    quote: "Review",
    version: 1,
  },
  answer: null,
  author: { id: "session-1", kind: "session" },
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  block_id: null,
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [{ label: "Ship" }],
  question: "Should this ship?",
  state: "open",
  urgency: "med",
};

export function markedCommentPath(id: string): string {
  return addressPath(
    buildIssuePath({ key: "CORE-1", kind: "artifact", slug: "spec" }),
    new URLSearchParams({ mark: id })
  );
}

export function CommentLink(): ReactNode {
  const navigate = useNavigate();

  return (
    <Button
      onClick={() => navigate(buildIssuePath({ id: "comment-1", key: "CORE-1", kind: "comment" }))}
    >
      Open comment
    </Button>
  );
}

export function SameCommentLink(): ReactNode {
  const navigate = useNavigate();

  return (
    <Button
      onClick={() => navigate(documentItemPath(specArtifact, { id: "comment-1", kind: "comment" }))}
    >
      Open the same comment
    </Button>
  );
}

export function KeptDetailsLinks(): ReactNode {
  const keeps = { [KEEPS_DETAILS_ATTRIBUTE]: "" };
  return (
    <>
      <a href="/issues/CORE-3" onClick={(event) => event.preventDefault()} {...keeps}>
        a turn's time
      </a>
      <span {...keeps}>
        <a href="/issues/CORE-4" onClick={(event) => event.preventDefault()}>
          a link inside a turn
        </a>
      </span>
    </>
  );
}

export function stubDocumentBridge(
  artifactId: string,
  overrides: Partial<DocumentBridge> = {}
): DocumentBridge {
  return {
    artifactId,
    focusBlock: () => {},
    focusMark: () => {},
    removeMark: () => {},
    remarkMark: () => ({ refused: "gone" }),
    retypeMark: () => ({ refused: "missing" }),
    setActiveBlocks: () => {},
    setActiveMarks: () => {},
    whenSent: async () => {},
    ...overrides,
  };
}

export function ReportEmptyLayoutButton({
  artifactId = specArtifact.id,
}: {
  artifactId?: string;
}): ReactNode {
  const { registerDocument, setBlockPlacements, setMarkPlacements } = useMargin();

  return (
    <Button
      onClick={() => {
        registerDocument(stubDocumentBridge(artifactId));
        setMarkPlacements(new Map());
        setBlockPlacements(new Map());
      }}
    >
      Report layout
    </Button>
  );
}

export function SelectedItemLabel(): ReactNode {
  const { selectedItemId } = useMargin();

  return <output aria-label="Selected margin item">{selectedItemId ?? "none"}</output>;
}

export const PHONE_WIDTH = 390;

export const DESKTOP_WIDTH = 1440;

const PX_PER_REM = 16;

const WIDTH_CLAUSE = /^\(\s*(?:(min|max)-width\s*:|width\s*(<=?|>=?))\s*(\d*\.?\d+)(px|rem)\s*\)$/;

const REDUCED_MOTION_CLAUSE = "(prefers-reduced-motion: reduce)";

const NEGATED = /^not all and\s+/i;

function viewportMatches(widthPx: number, remPx: number, query: string): boolean {
  if (NEGATED.test(query)) return !viewportMatches(widthPx, remPx, query.replace(NEGATED, ""));
  return query.split(/\s+and\s+/i).every((clause) => {
    if (clause.trim() === REDUCED_MOTION_CLAUSE) return false;
    const match = WIDTH_CLAUSE.exec(clause.trim());
    if (match === null) throw new Error(`stubViewport cannot read the media query "${query}"`);
    const [, bound, range, value, unit] = match;
    const px = Number(value) * (unit === "rem" ? remPx : 1);
    const operator = range ?? (bound === "min" ? ">=" : "<=");
    if (operator === "<") return widthPx < px;
    if (operator === "<=") return widthPx <= px;
    if (operator === ">") return widthPx > px;
    return widthPx >= px;
  });
}

export function stubViewport(
  widthPx: number,
  { remPx = PX_PER_REM }: { readonly remPx?: number } = {}
): () => void {
  const original = window.matchMedia;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: viewportMatches(widthPx, remPx, query),
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  return () => {
    window.matchMedia = original;
  };
}
