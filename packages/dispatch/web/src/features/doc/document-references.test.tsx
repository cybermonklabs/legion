import { beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import type { OfferedReference } from "@legion/proof-editor";
import { type QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../__tests__/shared-api";
import { ApiError } from "../../api/client";
import { openPageLoadScope, READ_SCOPE_QUIET_MS, readerOf } from "../../api/read-purpose";
import type {
  Agent,
  ArtifactText,
  Ask,
  AskRead,
  GraphReferences,
  IssueReferenceSummary,
} from "../../api/types";
import { statusGlyphElement } from "../../components/status-glyph";
import { framesByHand, type HeldFrames, waitInAct } from "../issue-page/outline-fixtures";
import { MarginAskCard } from "../margin/CommentsTab";
import { comment as commentFixture } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { fullBatches, PageReadTogether } from "../refs/reference-reads-together";
import * as referenceTarget from "../refs/reference-target";
import { blockQuery } from "../refs/reference-target";
import { type DispatchReferenceRoute, parseNodeReference, shortForm } from "../refs/routes";
import type { CreateEditor, EditorHandle } from "./editor";
import { DocumentRuntime } from "./runtime";
import { VersionView } from "./VersionView";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

answerTextReadsWithTheSeededText();

/**
 * The document surface's own shared reads (`documentSurfaceHandlers`), and the read this file
 * adds to them: the two issues the text names are seeded in the query cache below, so the only
 * key that reaches the summary route is one no issue holds.
 */
beforeEach(() => {
  answerRequests(
    http.get("/api/v1/issues/:key/summary", ({ params }) =>
      Response.json({ code: "NOT_FOUND", error: `no issue ${String(params.key)}` }, { status: 404 })
    ),
    ...documentSurfaceHandlers()
  );
});

/** The text every editor below holds: a bare issue key, a `#id` and a bare `dispatch://`
 *  reference, the three forms a document's own text writes. */
const TEXT = "See CORE-2 and #q2 and dispatch://CORE-1/artifact/design here.";

/** The address of a document, written bare above and, below, as the autolink a document stores
 *  for a link whose text is its own destination. */
const AUTOLINK = "dispatch://CORE-1/artifact/design";

const ask: Ask = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "alice", kind: "user" },
  block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
  block_id: "q2",
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Which way round?",
  state: "open",
  urgency: "med",
};

const askRead: AskRead = {
  answers: [],
  ask,
  claimant: null,
  edits: [],
  followers: [],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

const summary: IssueReferenceSummary = {
  documents: [
    {
      id: "artifact-1",
      kind: "doc",
      latest_version: 1,
      name: "spec.md",
      primary: true,
      slug: "spec",
    },
    {
      id: "artifact-2",
      kind: "doc",
      latest_version: 2,
      name: "design.md",
      primary: false,
      slug: "design",
    },
  ],
  key: "CORE-1",
  project: "CORE",
  status: "testing",
  title: "Ship the release",
};

const referenced: IssueReferenceSummary = {
  documents: [],
  key: "CORE-2",
  project: "CORE",
  status: "in_progress",
  title: "Fix the thing",
};

/** A query client holding everything the three references resolve through: the issue a bare key
 *  names, the question map the document's own source answers with and the ask a `#id` declares,
 *  and the issue whose document the bare reference names. */
function seededQueryClient(): QueryClient {
  const queryClient = createQueryClient();
  queryClient.setQueryData(["issue-summary", "CORE-1"], summary);
  queryClient.setQueryData(["issue-summary", "CORE-2"], referenced);
  // The question map of this document, under the key the route's read is cached by: the
  // document is the source of its own text (`refs.ScopeOf`).
  queryClient.setQueryData(["references", "questions", "artifact", artifact.id], {
    document: artifact.id,
    questions: [{ ask: ask.id, block_id: "q2", reference: `dispatch://CORE-1/ask/${ask.id}` }],
  });
  queryClient.setQueryData(["ask", "ask-1"], askRead);
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  return queryClient;
}

/** What the host last told the editor to draw: the words of each candidate to the title drawn
 *  over them, or null while it resolved none - the plain candidates' answers (`targets`), or the
 *  mentions' (`mentions`). */
function drawnTitles(
  references:
    | Record<"mentions" | "targets", ReadonlyMap<string, { title: string } | null>>
    | null
    | undefined,
  answers: "mentions" | "targets" = "targets"
): Record<string, string | null> {
  const drawn: Record<string, string | null> = {};
  for (const [words, target] of references?.[answers] ?? []) {
    drawn[words] = target?.title ?? null;
  }
  return drawn;
}

/** `keys` as the editor offers the candidates its reader found that no mention names. */
function plain(keys: readonly string[]): OfferedReference[] {
  return keys.map((key) => ({ key, mention: false }));
}

test("the live editor is told to draw a bare key's, a #id's and a bare reference's title", async () => {
  await warmMarkdownRenderer();
  const queryClient = seededQueryClient();
  const { editors, sync, view } = renderProofDocument({ queryClient });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    const references = editors[0]?.references;
    if (references === undefined || references === null) throw new Error("references missing");

    // The editor hands the host its own text and the host reads what it cites: the one reader
    // decides, so the words it answers are the words the candidates are keyed by.
    expect(references.scan(TEXT)).toEqual([
      { end: 10, key: "CORE-2", start: 4 },
      { end: 18, key: "#q2", start: 15 },
      { end: 56, key: "dispatch://CORE-1/artifact/design", start: 23 },
    ]);
    act(() => {
      references.onKeys(plain(["#q2", "CORE-2", "dispatch://CORE-1/artifact/design"]));
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual({
        "#q2": "Which way round?",
        "CORE-2": "CORE-2",
        "dispatch://CORE-1/artifact/design": "design.md",
      })
    );
    // A bare key reads as its status mark and its key, as a rendered body's link does, with its
    // key, its status's words and its title as its accessible name, and clicking it opens the issue
    // it names. The mark is the one every surface of the host draws.
    expect(editors[0]?.references?.targets.get("CORE-2")).toEqual({
      href: "dispatch://CORE-2",
      label: "CORE-2, In progress, Fix the thing",
      length: undefined,
      status: "in_progress",
      title: "CORE-2",
    });
    expect(editors[0]?.references?.statusMark).toBe(statusGlyphElement);
  } finally {
    view.unmount();
  }
});

/** Runs the frames `frames` holds, and lets the reads they start answer, until the host has told
 *  `editor` to draw `drawn`. */
async function untilDrawn(
  editor: { references: Parameters<typeof drawnTitles>[0] },
  frames: HeldFrames,
  drawn: Record<string, string | null>
): Promise<void> {
  for (let pass = 0; !Bun.deepEquals(drawnTitles(editor.references), drawn); pass += 1) {
    if (pass === 50) {
      throw new Error(`the editor drew ${JSON.stringify(drawnTitles(editor.references))}`);
    }
    await frames.run();
    await waitInAct(10);
  }
}

/** The editor of a document whose references the host offers it as `keys`, once the host has
 *  told it to draw `drawn`, the titles the cache answers: frames are run by hand
 *  (`framesByHand`). */
async function offeredEditor(keys: readonly string[], drawn: Record<string, string | null>) {
  const queryClient = seededQueryClient();
  const frames = framesByHand();
  const { editors, sync, view } = renderProofDocument({ queryClient });
  await sync();
  await waitFor(() => expect(editors[0]?.references).toBeDefined());
  const editor = editors[0];
  if (editor === undefined) throw new Error("editor missing");
  act(() => editor.references?.onKeys(plain(keys)));
  await untilDrawn(editor, frames, drawn);
  return { editor, frames, queryClient, view };
}

/** Counts the renders of the title of the reference `route` names from here on: each render
 *  reads its target (`useReferenceTarget`). */
function titleRenders(route: DispatchReferenceRoute | undefined): {
  count: () => number;
  restore: () => void;
} {
  const targets = spyOn(referenceTarget, "useReferenceTarget");
  return {
    count: () => targets.mock.calls.filter(([read]) => Bun.deepEquals(read, route)).length,
    restore: () => targets.mockRestore(),
  };
}

// A document can cite hundreds of references, and their titles answer one read at a time. Each set
// of titles handed to the editor draws the titles over the whole document, so the titles that
// answer within a frame are handed to it together, in that frame, before it is painted, as one set
// that replaces the last - never through none, which would drop every title and have the editor
// read the whole document again - and a title whose own read did not change is not drawn again.
test("the titles that answer within a frame reach the editor together in it, drawing no other title again", async () => {
  const { editor, frames, queryClient, view } = await offeredEditor(
    ["CORE-3", "CORE-4", AUTOLINK],
    {
      "CORE-3": null,
      "CORE-4": null,
      [AUTOLINK]: "design.md",
    }
  );
  // Every set the host hands the editor from here on, none (`null`) among them.
  const handed: unknown[] = [];
  let current = editor.references;
  Object.defineProperty(editor, "references", {
    configurable: true,
    get: () => current,
    set: (next: typeof current) => {
      current = next;
      handed.push(next);
    },
  });
  const documentTitle = titleRenders(parseNodeReference(AUTOLINK));
  try {
    act(() => {
      queryClient.setQueryData(["issue-summary", "CORE-3"], { ...referenced, key: "CORE-3" });
    });
    act(() => {
      queryClient.setQueryData(["issue-summary", "CORE-4"], { ...referenced, key: "CORE-4" });
    });
    expect(handed).toEqual([]);
    act(() => {
      frames.runNow();
      // Drawn inside the frame's own callback, not in a task after it.
      expect(drawnTitles(current)).toEqual({
        "CORE-3": "CORE-3",
        "CORE-4": "CORE-4",
        [AUTOLINK]: "design.md",
      });
    });
    expect(handed).toEqual([current]);
    expect(documentTitle.count()).toBe(0);
  } finally {
    documentTitle.restore();
    frames.restore();
    view.unmount();
  }
});

// Each reading of the document's text - a reference added or taken out, a question map that
// answers - answers every reference's route in an object of its own, and a title draws again
// when its route does.
test("a reading of the text that changes no reference's route draws no title again", async () => {
  const { editor, frames, view } = await offeredEditor([AUTOLINK], { [AUTOLINK]: "design.md" });
  const documentTitle = titleRenders(parseNodeReference(AUTOLINK));
  try {
    act(() => editor.references?.onKeys(plain([AUTOLINK, "CORE-2"])));
    await untilDrawn(editor, frames, { [AUTOLINK]: "design.md", "CORE-2": "CORE-2" });
    expect(documentTitle.count()).toBe(0);
  } finally {
    documentTitle.restore();
    frames.restore();
    view.unmount();
  }
});

// A document the reader leaves asks for no frame on its way out: React lets its host go before its
// titles, and each title's leaving reports its name gone.
test("a document unmounted once its titles are drawn leaves no frame asked for", async () => {
  const { frames, view } = await offeredEditor(["CORE-2", AUTOLINK], {
    "CORE-2": "CORE-2",
    [AUTOLINK]: "design.md",
  });
  let mounted = true;
  try {
    for (let pass = 0; frames.asked().length > 0; pass += 1) {
      if (pass === 20) throw new Error("the document never stopped asking for frames");
      await frames.run();
      await waitInAct(10);
    }
    view.unmount();
    mounted = false;
    expect(frames.asked()).toEqual([]);
  } finally {
    frames.restore();
    if (mounted) view.unmount();
  }
});

// In the editor, an issue, by its own address or by a tab of its page that reads as the issue
// (`dispatch://CORE-1/plan`), is drawn as its status mark and its key, its title in its accessible
// name, once its summary is read; a document of the issue is drawn by its own name with no mark.
// The mark follows the status as the summary is read again.
test("an issue target carries its status and its name, its title the key, and follows a status change", async () => {
  await warmMarkdownRenderer();
  const queryClient = seededQueryClient();
  const { editors, sync, view } = renderProofDocument({ queryClient });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(
        plain(["CORE-2", "dispatch://CORE-1/plan", "dispatch://CORE-1/artifact/design"])
      );
    });

    // The tab reads as the issue, so the title links to the issue's own address.
    await waitFor(() =>
      expect(editors[0]?.references?.targets.get("dispatch://CORE-1/plan")).toEqual({
        href: "dispatch://CORE-1",
        label: "CORE-1, Testing, Ship the release",
        length: undefined,
        status: "testing",
        title: "CORE-1",
      })
    );
    expect(editors[0]?.references?.targets.get("dispatch://CORE-1/artifact/design")).toEqual({
      href: "dispatch://CORE-1/artifact/design",
      length: undefined,
      title: "design.md",
    });

    act(() => {
      queryClient.setQueryData(["issue-summary", "CORE-2"], { ...referenced, status: "done" });
    });
    await waitFor(() =>
      expect(editors[0]?.references?.targets.get("CORE-2")).toEqual({
        href: "dispatch://CORE-2",
        label: "CORE-2, Done, Fix the thing",
        length: undefined,
        status: "done",
        title: "CORE-2",
      })
    );
  } finally {
    view.unmount();
  }
});

test("a #id the author left a hyphen on draws its title over the id alone", async () => {
  await warmMarkdownRenderer();
  const queryClient = seededQueryClient();
  const { editors, sync, view } = renderProofDocument({ queryClient });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(plain(["#q2-"]));
    });

    // The question is q2, so the title stands for `#q2`, the three characters the reference
    // names, and the `-` the author typed stays their own text.
    await waitFor(() =>
      expect(editors[0]?.references?.targets.get("#q2-")).toEqual({
        href: "dispatch://CORE-1/ask/ask-1",
        length: 3,
        title: "Which way round?",
      })
    );
  } finally {
    view.unmount();
  }
});

test("a key no issue holds and a #id no question declares are left as the author wrote them", async () => {
  jest.useFakeTimers();
  await warmMarkdownRenderer();
  const queryClient = seededQueryClient();
  const { editors, sync, view } = renderProofDocument({ queryClient });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(plain(["#q9", "CORE-404"]));
    });

    await tick(20);
    expect(drawnTitles(editors[0]?.references)).toEqual({ "#q9": null, "CORE-404": null });
  } finally {
    realClock();
    view.unmount();
  }
});

test("the live editor is told to draw the title for a link whose text is its own address", async () => {
  const queryClient = seededQueryClient();
  const { editors, sync, view } = renderProofDocument({ queryClient });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    const references = editors[0]?.references;
    if (references === undefined || references === null) throw new Error("references missing");

    // What the editor asks of a link whose text is its destination: the reader must read that
    // destination as one reference running end to end, which is then the candidate's key.
    expect(references.scan(AUTOLINK)).toEqual([{ end: AUTOLINK.length, key: AUTOLINK, start: 0 }]);
    act(() => {
      references.onKeys(plain([AUTOLINK]));
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual({ [AUTOLINK]: "design.md" })
    );
  } finally {
    view.unmount();
  }
});

const SESSION = "01a1058e-f14f-7684-87eb-3dc885955551";

/** The session the mentions below name, as the registry lists it now: renamed since the
 *  mentions were written. */
const renamed: Agent = {
  capabilities: [],
  dir: "/workspaces/planner",
  host: "host-a",
  last_activity: null,
  last_seen: 1_700_000_000_000,
  machine_id: "host-a",
  open_asks: 0,
  roles: [],
  session_id: SESSION,
  state: "live",
  title: "Planner now",
};

/** The session holding the reviewer role, as the registry lists it: a role reference is named
 *  while a session it lists holds the role. */
const reviewing: Agent = {
  ...renamed,
  dir: "/workspaces/reviewer",
  roles: ["reviewer"],
  session_id: "01a1058e-f14f-7684-87eb-3dc885955552",
  title: "Reviewer",
};

/** The listener lists `agents`: the page's states read answers the rows of the sessions and the
 *  roles its query names, as the server does. */
function listening(agents: Agent[]): void {
  answerRequests(
    http.get("/api/v1/agents/states", async ({ request }) => {
      const query = new URL(request.url).searchParams;
      const items = await statesOf(agents)(query.getAll("id"), query.getAll("role"));
      return Response.json({ items, limit: 100, offset: 0, total: items.length });
    })
  );
}

// R4 and R5 in the editor, as a rendered body reads them: a party's mention - the editor offers
// its address as a mention - is drawn as `@` and the current name, a link with `@` words to
// anything but a party is left as its words, a known person is drawn as their login and no link,
// and a role a session holds as its token, linked. A session's live page is no reference in the
// shared grammar, so a link to it is never offered at all, and keeps its words as a rendered body
// does.
test("the live editor draws a mention as @ and the party's current name, a person as their login and a role as its token", async () => {
  const queryClient = seededQueryClient();
  listening([renamed, reviewing]);
  queryClient.setQueryData(["users"], [{ login: "dana@example.test" }]);
  const { editors, sync, view } = renderProofDocument({ queryClient });
  const address = `dispatch://agent/${SESSION}`;

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    const references = editors[0]?.references;
    if (references === undefined || references === null) throw new Error("references missing");
    expect(references.scan(`${window.location.origin}/agents/${SESSION}/live`)).toEqual([]);
    act(() => {
      references.onKeys([
        { key: address, mention: true },
        { key: "dispatch://CORE-2", mention: true },
        ...plain(["dispatch://person/dana@example.test", "dispatch://role/reviewer"]),
      ]);
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references, "mentions")).toEqual({
        [address]: "@Planner now",
        "dispatch://CORE-2": null,
      })
    );
    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual({
        "dispatch://person/dana@example.test": "dana@example.test",
        "dispatch://role/reviewer": "reviewer",
      })
    );
    const targets = editors[0]?.references?.targets;
    expect(editors[0]?.references?.mentions.get(address)?.href).toBe(address);
    expect(targets?.get("dispatch://person/dana@example.test")?.href).toBeUndefined();
    expect(targets?.get("dispatch://role/reviewer")?.href).toBe("dispatch://role/reviewer");
  } finally {
    view.unmount();
  }
});

// The editor and the host agree on a mention through the typed field alone
// (`OfferedReference.mention`): the editor offers a party's address once as its own link's words
// and once as a mention's, and draws each from its own map (`@legion/proof-editor`'s
// `reference-decorations.test.ts`), so the host answers the first in `targets` as the party's
// name and the second in `mentions` as the mention sign and that name - never one for the other.
test("the host answers a mention the editor offers in the map the editor draws mentions from", async () => {
  const queryClient = seededQueryClient();
  listening([renamed]);
  const { editors, sync, view } = renderProofDocument({ queryClient });
  const address = `dispatch://agent/${SESSION}`;

  try {
    await sync();
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys([
        { key: address, mention: false },
        { key: address, mention: true },
      ]);
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references, "mentions")).toEqual({ [address]: "@Planner now" })
    );
    expect(drawnTitles(editors[0]?.references)).toEqual({ [address]: "Planner now" });
  } finally {
    view.unmount();
  }
});

// A session Dispatch holds a record of that has no title has no name for a mention to read as:
// its mention is drawn as the mention sign and the session's short form, as a rendered body
// draws it, never left as the words its writer chose, which would pass for a current name. The
// same address written as its own link's words is still a link in those words.
test("the live editor draws a mention of a known session with no title as @ and its short form", async () => {
  const queryClient = seededQueryClient();
  listening([{ ...renamed, title: "" }]);
  const { editors, sync, view } = renderProofDocument({ queryClient });
  const address = `dispatch://agent/${SESSION}`;

  try {
    await sync();
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys([
        { key: address, mention: false },
        { key: address, mention: true },
      ]);
    });

    const short = shortForm({ kind: "agent-session", session: SESSION });
    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references, "mentions")).toEqual({ [address]: `@${short}` })
    );
    expect(drawnTitles(editors[0]?.references)).toEqual({ [address]: address });
  } finally {
    view.unmount();
  }
});

// The editor draws a reference's title over the words it covers, so the title prints how the post
// it names stands: a deleted comment's citation ends on its deleted line, never the empty headline
// of its cleared body, and an edited message's citation carries ` · edited` (`useReferenceLabel`).
// The rows load the lazily loaded Markdown engine before they render, as the rows above do: its
// own 2 s wait is for the titles alone, and the web-cold lane holds the engine's loads 2 to 3 s.
test("the live editor is told to draw a deleted comment as deleted and an edited message as edited", async () => {
  await warmMarkdownRenderer();
  const deleted = "5b0e2c41-7d3a-4f6e-8a1b-2c3d4e5f6a7b";
  const edited = "7d2a4e63-9f5c-4b8a-8c3d-4e5f6a7b8c9d";
  const queryClient = seededQueryClient();
  queryClient.setQueryData(["comment", deleted], {
    comment: {
      author: { id: "alice", kind: "user" },
      body: "",
      deleted_at: "2026-11-13T12:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
      edited_at: null,
      id: deleted,
      issue_key: "CORE-1",
    },
    replies: [],
  });
  queryClient.setQueryData(["issue-message", "CORE-1", edited], {
    message: {
      author: { id: "alice", kind: "user" },
      body: "Shipped it, as corrected.",
      deleted_at: null,
      deleted_by: null,
      edited_at: "2026-11-13T12:00:00Z",
      id: edited,
      issue_key: "CORE-1",
    },
    replies: [],
  });
  const { editors, sync, view } = renderProofDocument({ queryClient });
  const comment = `dispatch://CORE-1/comment/${deleted}`;
  const message = `dispatch://CORE-1/message/${edited}`;

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(plain([comment, message]));
    });

    await waitFor(
      () =>
        expect(drawnTitles(editors[0]?.references)).toEqual({
          [comment]: "CORE-1 · comment by alice · Deleted by alice",
          [message]: "CORE-1 · message by alice · edited",
        }),
      { timeout: 2000 }
    );
  } finally {
    view.unmount();
  }
});

function CurrentRoute(): ReactNode {
  const location = useLocation();
  return (
    <>
      <div data-testid="current-route">{location.pathname}</div>
      {/* The whole of where the reader is: a click that navigates to the empty path keeps none
          of the version and the block they were reading. */}
      <div data-testid="current-location">
        {`${location.pathname}${location.search}${location.hash}`}
      </div>
    </>
  );
}

/** The past version of the document, rendered as the document page renders it, with the reader
 *  standing at `at`. */
function renderVersion(
  markdown: string = TEXT,
  at = "/",
  {
    beside,
    fake = fakeDocumentRuntime(),
    queryClient = seededQueryClient(),
  }: {
    beside?: ReactNode;
    fake?: ReturnType<typeof fakeDocumentRuntime>;
    queryClient?: QueryClient;
  } = {}
) {
  queryClient.setQueryData(["artifact", "artifact-1", "version", 1], {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown,
    // The version page draws the server's reading of the stored text and parses nothing itself,
    // so a version a test invents carries the reading the page's own engine makes of that text
    // (`__tests__/display-trees`). `warmMarkdownRenderer` must have resolved first.
    markdown_tree: displayTree(markdown),
    named: false,
    number: 1,
    summary: null,
  });
  const view = render(
    <MemoryRouter initialEntries={[at]}>
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={fake.runtime}>
          <PageReadTogether page={at}>
            <CurrentRoute />
            <VersionView
              artifactId="artifact-1"
              asks={[]}
              createdAt="2026-09-09T00:00:00Z"
              definePlace={undefined}
              highlight={undefined}
              issueKey="CORE-1"
              keyScope="document"
              owner={undefined}
              version={1}
            />
            {beside}
          </PageReadTogether>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { ...fake, queryClient, view };
}

test("a past version is told to draw the same three titles over its own text", async () => {
  await warmMarkdownRenderer();
  const { editors, view } = renderVersion();

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    const references = editors[0]?.references;
    if (references === undefined || references === null) throw new Error("references missing");
    act(() => {
      references.onKeys(plain(references.scan(TEXT).map((candidate) => candidate.key)));
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual({
        "#q2": "Which way round?",
        "CORE-2": "CORE-2",
        "dispatch://CORE-1/artifact/design": "design.md",
      })
    );
  } finally {
    view.unmount();
  }
});

test("a past version is told to draw the title for a link whose text is its own address", async () => {
  await warmMarkdownRenderer();
  const { editors, view } = renderVersion(`See [${AUTOLINK}](${AUTOLINK}) here.`);

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    const references = editors[0]?.references;
    if (references === undefined || references === null) throw new Error("references missing");
    // The editor reads a link whose text is its destination as one candidate of that address.
    expect(references.scan(AUTOLINK)).toEqual([{ end: AUTOLINK.length, key: AUTOLINK, start: 0 }]);
    act(() => {
      references.onKeys(plain([AUTOLINK]));
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual({ [AUTOLINK]: "design.md" })
    );
  } finally {
    view.unmount();
  }
});

/** Three comments a document links, by whole id, in key order: the order the editor offers its
 *  candidates in and the titles mount in. */
const LINKED_COMMENTS = [
  "1a2b3c4d-0000-4000-8000-000000000001",
  "1a2b3c4d-0000-4000-8000-000000000002",
  "1a2b3c4d-0000-4000-8000-000000000003",
];

/** The read of several records a document view sends, answering each comment's single read as
 *  the server answers it (`commentReadOf`): the comment, by alice, with no replies. */
function answerCommentReadsTogether() {
  return spyOn(api, "getReferenceReads").mockImplementation((reads) =>
    Promise.resolve({
      items: reads.map((read) => ({
        body: commentReadOf(read.slice(read.lastIndexOf("/") + 1)),
        read,
        status: 200,
      })),
      limit: reads.length,
      offset: 0,
      total: reads.length,
    } as never)
  );
}

// A document's links read their records together: the titles of every link the editor reports
// go in one read of several records, whose members are each comment's single read, and no
// comment is read alone. The records land under their own keys, so an event that refreshes one
// of them reads it again in a read of several too, never alone.
test("a document's link titles read their records together, and a refresh of one does too", async () => {
  await warmMarkdownRenderer();
  const references = LINKED_COMMENTS.map((id) => `dispatch://CORE-1/comment/${id}`);
  const getComment = spyOn(api, "getComment");
  const getReferenceReads = answerCommentReadsTogether();
  const { editors, queryClient, view } = renderVersion(references.join(" and "));

  try {
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(plain(references));
    });
    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual(
        Object.fromEntries(references.map((reference) => [reference, "CORE-1 · comment by alice"]))
      )
    );
    expect(getReferenceReads.mock.calls).toEqual([
      [LINKED_COMMENTS.map((id) => `/api/v1/comments/${id}`)],
    ]);
    expect(getComment).not.toHaveBeenCalled();

    await act(() => queryClient.invalidateQueries({ queryKey: ["comment", LINKED_COMMENTS[0]] }));
    await waitFor(() => expect(getReferenceReads).toHaveBeenCalledTimes(2));
    expect(getReferenceReads.mock.calls[1]).toEqual([[`/api/v1/comments/${LINKED_COMMENTS[0]}`]]);
    expect(getComment).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getReferenceReads.mockRestore();
    getComment.mockRestore();
  }
});

// The real margin card and document share one loader. A late editor keeps the margin's thread
// and its options' map in the document's first request, while the card still draws the issue
// list's question and options. Its answer fills the card's own ask-thread key, replies included;
// the map's answer then reads the option's ask through the same loader.
test("a margin ask shares the document's reads and draws its question and options before its thread", async () => {
  const cardId = "9a8b7c6d-0000-4000-8000-000000000001";
  const optionId = "9a8b7c6d-0000-4000-8000-000000000002";
  const cardAsk: Ask = { ...ask, id: cardId, options: [{ label: "#q2" }] };
  const optionAsk: Ask = { ...ask, id: optionId, question: "Take the blue road?" };
  const replyTexts = ["First reply on the margin ask.", "Second reply on the margin ask."];
  const cardThread: AskRead = {
    ...askRead,
    ask: cardAsk,
    replies: replyTexts.map((body, index) => ({
      ...commentFixture,
      anchor: null,
      ask_id: cardId,
      body,
      id: `margin-reply-${index}`,
    })),
  };
  const map = {
    document: artifact.id,
    questions: [{ ask: optionId, block_id: "q2", reference: `dispatch://CORE-1/ask/${optionId}` }],
  };
  const queryClient = seededQueryClient();
  // The page does not know the document's map yet, as on a freshly opened issue page, so the
  // options' `#q2` reads it through the page's loader. The version's own text writes no `#id`.
  queryClient.removeQueries({
    exact: true,
    queryKey: ["references", "questions", "artifact", artifact.id],
  });
  const references = LINKED_COMMENTS.map((id) => `dispatch://CORE-1/comment/${id}`);
  const base = fakeDocumentRuntime();
  const releaseBuild = base.holdBuilds();
  const fake: ReturnType<typeof fakeDocumentRuntime> = {
    ...base,
    runtime: {
      ...base.runtime,
      // The real reference plugin reports candidates synchronously when it is handed its
      // reader. Report them here too, before DocumentReferences opens the first wave.
      createEditor: async (...args): Promise<EditorHandle> => {
        const editor = await base.runtime.createEditor(...args);
        return {
          ...editor,
          setReferences(value) {
            editor.setReferences(value);
            value?.onKeys(plain(references));
          },
        };
      },
    },
  };
  const releaseReads = Promise.withResolvers<void>();
  const getAsk = spyOn(api, "getAsk");
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  // The card of a block's ask reads the block's question from its document, one read for the
  // page whatever its cards (`useBlockQuestion`); this document holds no such block, so the card
  // shows the ask's own question.
  const blockText = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue({
    blocks: [],
    markdown: "",
  } as never);
  const getReferenceReads = spyOn(api, "getReferenceReads").mockImplementation(async (reads) => {
    await releaseReads.promise;
    return {
      items: reads.map((read) => ({
        body: read.startsWith("/api/v1/references/questions?")
          ? map
          : read === `/api/v1/asks/${cardId}`
            ? cardThread
            : read === `/api/v1/asks/${optionId}`
              ? { ...askRead, ask: optionAsk }
              : commentReadOf(read.slice(read.lastIndexOf("/") + 1)),
        read,
        status: 200,
      })),
      limit: reads.length,
      offset: 0,
      total: reads.length,
    } as never;
  });
  const { editors, view } = renderVersion(references.join(" and "), "/", {
    beside: (
      <MarginAskCard
        artifactSlug="spec"
        ask={cardAsk}
        owner={{ key: "CORE-1", kind: "issue" }}
        section="needs-you"
        selected={false}
      />
    ),
    fake,
    queryClient,
  });
  try {
    await waitFor(() =>
      expect(queryClient.getQueryState(["ask-thread", cardId])?.fetchStatus).toBe("fetching")
    );
    // One loader turn after the card subscribed: a request could have gone, but the document
    // still builds, so the first wave is not open yet.
    await act(async () => {
      await new Promise<void>((resolve) => setTimeout(resolve, 0));
    });
    expect(getReferenceReads).not.toHaveBeenCalled();
    await act(async () => releaseBuild());
    await waitFor(() => expect(getReferenceReads).toHaveBeenCalledTimes(1));
    const card = view.container.querySelector<HTMLElement>(`[data-margin-item="${cardId}"]`);
    if (card === null) throw new Error("the margin's open ask card was not drawn");
    expect(within(card).getByText(cardAsk.question)).toBeDefined();
    expect(card.textContent).toContain("#q2");
    expect(card.textContent).not.toContain(replyTexts[0]);
    const first = getReferenceReads.mock.calls[0]?.[0] ?? [];
    expect(first).toContain(`/api/v1/asks/${cardId}`);
    for (const id of LINKED_COMMENTS) expect(first).toContain(`/api/v1/comments/${id}`);
    expect(first.some((read) => read.startsWith("/api/v1/references/questions?"))).toBe(true);
    expect(getAsk).not.toHaveBeenCalled();

    await act(async () => releaseReads.resolve());
    await waitFor(() => {
      for (const text of replyTexts) expect(within(card).getByText(text)).toBeDefined();
      expect(queryClient.getQueryData<AskRead>(["ask-thread", cardId])).toEqual(cardThread);
      expect(queryClient.getQueryData<AskRead>(["ask", optionId])?.ask).toEqual(optionAsk);
      expect(drawnTitles(editors[0]?.references)).toEqual(
        Object.fromEntries(references.map((reference) => [reference, "CORE-1 · comment by alice"]))
      );
    });
    expect(getReferenceReads.mock.calls.flatMap(([reads]) => reads)).toContain(
      `/api/v1/asks/${optionId}`
    );
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    releaseBuild();
    releaseReads.resolve();
    view.unmount();
    queryClient.clear();
    getReferenceReads.mockRestore();
    subscribers.mockRestore();
    blockText.mockRestore();
    getAsk.mockRestore();
  }
});

/** A comment the document links with a shortened id, as its author wrote it, and the whole id the
 *  graph read of that prefix answers. */
const SHORTENED = "dispatch://CORE-1/comment/5e6f7a8b";
const SHORTENED_WHOLE = "5e6f7a8b-0000-4000-8000-000000000009";

// A link written with a shortened id is resolved by its own graph read, and the record behind it
// is read under its whole id with the page's other records. The page's reads wait for that graph
// read however late it answers - here a minute, far past any quiet time a loader could guess - so
// the document's links still take one read of several records, and the record the graph read
// named is in it rather than in a second request or a read of its own.
test("a shortened link's record is read with the page's records, however late its graph read answers", async () => {
  jest.useFakeTimers();
  await warmMarkdownRenderer();
  const keys = [...LINKED_COMMENTS.map((id) => `dispatch://CORE-1/comment/${id}`), SHORTENED];
  const graphRead = Promise.withResolvers<GraphReferences>();
  const ownGetReferences = api.getReferences.bind(api);
  const getReferences = spyOn(api, "getReferences").mockImplementation((reference, options) =>
    reference === SHORTENED ? graphRead.promise : ownGetReferences(reference, options)
  );
  const getComment = spyOn(api, "getComment");
  const getReferenceReads = answerCommentReadsTogether();
  const { editors, view } = renderVersion(keys.join(" and "));

  try {
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(plain(keys));
    });
    await waitFor(() =>
      expect(getReferences.mock.calls.some(([reference]) => reference === SHORTENED)).toBe(true)
    );
    await tick(60_000);
    expect(getReferenceReads).not.toHaveBeenCalled();

    await act(async () => {
      graphRead.resolve({
        edges: [],
        node: graphNode({
          id: SHORTENED_WHOLE,
          kind: "comment",
          ref: `dispatch://CORE-1/comment/${SHORTENED_WHOLE}`,
        }),
      });
    });
    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)[SHORTENED]).toBe("CORE-1 · comment by alice")
    );
    expect(getReferenceReads.mock.calls).toEqual([
      [[...LINKED_COMMENTS, SHORTENED_WHOLE].map((id) => `/api/v1/comments/${id}`)],
    ]);
    expect(getComment).not.toHaveBeenCalled();
  } finally {
    realClock();
    view.unmount();
    getReferences.mockRestore();
    getReferenceReads.mockRestore();
    getComment.mockRestore();
  }
});

/** A block of a comment the document links, which a delete took with its comment: the block's
 *  graph read answers 404, and the comment's own read says it was deleted. */
const DELETED_COMMENT = "9a8b7c6d-0000-4000-8000-000000000010";
const DELETED_BLOCK = `dispatch://CORE-1/comment/${DELETED_COMMENT}#b-b2`;

/** The single read of comment `id` as the server answers it: by alice, with no replies, and
 *  deleted where it is `DELETED_COMMENT`. */
function commentReadOf(id: string) {
  const deleted = id === DELETED_COMMENT;
  return {
    comment: {
      author: { id: "alice", kind: "user" },
      body: deleted ? "" : "A remark.",
      deleted_at: deleted ? "2026-12-10T19:00:00Z" : null,
      deleted_by: deleted ? { id: "alice", kind: "user" } : null,
      edited_at: null,
      id,
      issue_key: "CORE-1",
    },
    replies: [],
  };
}

/** Two hundred comments a document links by whole id: more than one read of several records
 *  holds, by the characters of query string its client keeps each request within. */
const MANY_COMMENTS = Array.from(
  { length: 200 },
  (_, index) => `${String(index).padStart(8, "0")}-0000-4000-8000-00000000abcd`
);

// A link to a block of a comment or a message whose graph read answers that the block is gone
// reads that post, to say whether a delete took it. That read is one the block read's answer
// makes. Every request is one kind, so the block read leads the first request, which the
// document's comments fill; the last request, the comments that did not fit, waits for the block
// read however late it answers - here a minute, far past any quiet time a loader could guess -
// and the post read joins it. So the page sends two requests, the first full, rather than a
// third, partial one for the post.
test("a gone block's post read joins the page's last request, however late the block read answers", async () => {
  jest.useFakeTimers();
  await warmMarkdownRenderer();
  const keys = [...MANY_COMMENTS.map((id) => `dispatch://CORE-1/comment/${id}`), DELETED_BLOCK];
  const blockRead = blockQuery(DELETED_BLOCK).meta?.referenceRead;
  if (typeof blockRead !== "string") throw new Error("a block's graph read names no single read");
  const commentReads = MANY_COMMENTS.map((id) => `/api/v1/comments/${id}`);
  const [first, last, ...beyond] = fullBatches([blockRead, ...commentReads], (read) => read);
  if (first === undefined || last === undefined || beyond.length > 0) {
    throw new Error("the document's reads should fill one request and leave a second");
  }
  const blockAnswer = Promise.withResolvers<unknown>();
  const member = (read: string) =>
    read === blockRead
      ? { body: { code: "NOT_FOUND", error: "block not found" }, read, status: 404 }
      : { body: commentReadOf(read.slice(read.lastIndexOf("/") + 1)), read, status: 200 };
  const answerOf = (reads: readonly string[]) => ({
    items: reads.map(member),
    limit: reads.length,
    offset: 0,
    total: reads.length,
  });
  const getComment = spyOn(api, "getComment");
  const getReferenceReads = spyOn(api, "getReferenceReads").mockImplementation(
    (reads) =>
      (reads.includes(blockRead)
        ? blockAnswer.promise.then(() => answerOf(reads))
        : Promise.resolve(answerOf(reads))) as never
  );
  const { editors, view } = renderVersion(keys.join(" and "));

  try {
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(plain(keys));
    });
    await waitFor(() => expect(getReferenceReads).toHaveBeenCalledTimes(1));
    await tick(60_000);
    expect(getReferenceReads.mock.calls).toEqual([[first]]);

    await act(async () => {
      blockAnswer.resolve(undefined);
    });
    await waitFor(() => expect(getReferenceReads).toHaveBeenCalledTimes(2));
    await tick(1_000);
    expect(getReferenceReads.mock.calls).toEqual([
      [first],
      [[...last, `/api/v1/comments/${DELETED_COMMENT}`]],
    ]);
    expect(getComment).not.toHaveBeenCalled();
  } finally {
    realClock();
    view.unmount();
    getReferenceReads.mockRestore();
    getComment.mockRestore();
  }
});

test("a click on a reference in a past version opens what it names", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const { editors, view } = renderVersion();

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    const root = editors[0]?.root;
    if (root === undefined) throw new Error("editor root missing");
    // What the editor draws over a resolved reference: a link carrying its target, which is
    // also what its Markdown serializer leaves on a `dispatch://` link mark.
    act(() => {
      root.innerHTML =
        '<p><a class="dispatch-reference" role="link" aria-label="CORE-2, In progress, Fix the thing" data-dispatch-href="dispatch://CORE-2">CORE-2</a></p>';
    });
    const anchor = root.querySelector("a");
    if (anchor === null) throw new Error("anchor missing");

    await user.click(anchor);
    expect(within(view.container).getByTestId("current-route").textContent).toBe("/issues/CORE-2");
  } finally {
    view.unmount();
  }
});

// Nothing shows a person (R5), so a click on the mention of one is the link's own and opens
// nothing: the reader stays on the version and the block they were reading, where the empty
// path this used to navigate to took them off both.
test("a click on a person in a document opens nothing and keeps the reader's place", async () => {
  const user = userEvent.setup();
  const at = "/projects/CORE/documents/design?v=2#b-one";
  const { editors, view } = renderVersion(TEXT, at);

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    const root = editors[0]?.root;
    if (root === undefined) throw new Error("editor root missing");
    // A person's mention as the document stores and draws it: a link whose words are their
    // name, its `dispatch://` target sanitized out of the href and carried beside it.
    act(() => {
      root.innerHTML =
        '<p><a data-dispatch-href="dispatch://person/alice@example.com" href="">alice@example.com</a></p>';
    });
    const anchor = root.querySelector("a");
    if (anchor === null) throw new Error("anchor missing");

    await user.click(anchor);
    expect(within(view.container).getByTestId("current-location").textContent).toBe(at);
  } finally {
    view.unmount();
  }
});

// The reads of the references an editor's text holds as it opens are the reads of the page that
// mounted it, however long the editor takes to open (`DocumentReferences`): the scope open at the
// mount stays open until the editor has read its text and the first reads of what it found have
// subscribed, or it found nothing, and no longer, and an opening that ends any other way lets it
// go. Each row opens the page-load scope, keeps the editor's opening going past the scope's quiet
// wait on the fake clock, and reads what each read named itself on its request.

/** The page's load: the page-load scope open on a fresh client, the reads the references below
 *  make answered with what each request named itself kept by its path, and `probe`, which reads
 *  an issue's summary as any mount does at that moment and answers what that read named. */
function pageLoad() {
  const named = new Map<string, string | null>();
  const keep = (request: Request) => {
    named.set(new URL(request.url).pathname, request.headers.get("Dispatch-Web-Read"));
  };
  answerRequests(
    http.get("/api/v1/issues/:key/summary", ({ params, request }) => {
      keep(request);
      const key = String(params.key);
      return Response.json(key === "CORE-1" ? summary : { ...referenced, key });
    }),
    http.get("/api/v1/references/questions", ({ request }) => {
      keep(request);
      return Response.json({
        document: artifact.id,
        questions: [{ ask: ask.id, block_id: "q2", reference: `dispatch://CORE-1/ask/${ask.id}` }],
      });
    }),
    http.get("/api/v1/asks/:id", ({ request }) => {
      keep(request);
      return Response.json(askRead);
    })
  );
  const queryClient = createQueryClient();
  openPageLoadScope(queryClient);
  const probe = async (key: string): Promise<string | null | undefined> => {
    const path = `/api/v1/issues/${key}/summary`;
    const stop = new QueryObserver(queryClient, {
      queryFn: (context) => readerOf(context).getIssueSummary(key),
      queryKey: ["scope probe", key],
    }).subscribe(() => {});
    try {
      await waitFor(() => expect(named.has(path)).toBe(true));
    } finally {
      stop();
    }
    return named.get(path);
  };
  return { named, probe, queryClient };
}

/** `fake`, whose editors read `text` as the editor's own plugin reads what an editor holds: the
 *  first `setReferences` reads the whole text and offers the distinct keys it found before it
 *  returns, offering nothing for a text that cites nothing, and a later one offers again only a
 *  set of keys that changed (`@legion/proof-editor`'s `reference-decorations.ts`). The first
 *  reading takes `firstReadingMs` of the fake clock, as a long text's does: every timer of the
 *  page due by then runs before it offers what it found. */
function readingText(
  fake: FakeDocumentRuntime,
  text: string,
  firstReadingMs = 0
): FakeDocumentRuntime {
  const createEditor: CreateEditor = async (root, options) => {
    const handle = await fake.runtime.createEditor(root, options);
    const draw = handle.setReferences.bind(handle);
    let offered: string | undefined;
    handle.setReferences = (references) => {
      draw(references);
      if (references === null) return;
      const keys = [...new Set(references.scan(text).map(({ key }) => key))].sort();
      if (offered === undefined) jest.advanceTimersByTime(firstReadingMs);
      const changed = keys.join("\n") !== (offered ?? "");
      offered = keys.join("\n");
      if (changed) references.onKeys(plain(keys));
    };
    return handle;
  };
  return { ...fake, runtime: { ...fake.runtime, createEditor } };
}

test("an editor whose build and first reading outlast the quiet wait reads its first references and what they lead to as the page's load, and a later one in the background", async () => {
  await warmMarkdownRenderer();
  jest.useFakeTimers();
  const { named, queryClient } = pageLoad();
  const fake = fakeDocumentRuntime({ text: TEXT });
  const letGo = fake.holdBuilds();
  const { editors, sync, view } = renderProofDocument({
    fake: readingText(fake, TEXT, READ_SCOPE_QUIET_MS * 2),
    queryClient,
  });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    // The build holds its handle back past the quiet wait, long after the page's own reads have
    // settled, and nothing the text cites has been read yet.
    await tick(READ_SCOPE_QUIET_MS * 2);
    expect([...named.keys()]).toEqual([]);
    await act(async () => {
      letGo();
      await settle();
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual({
        "#q2": "Which way round?",
        "CORE-2": "CORE-2",
        "dispatch://CORE-1/artifact/design": "design.md",
      })
    );
    // The key's issue, the document's question map and the ask it names for `#q2`, and the issue
    // holding the document the bare reference names.
    expect(Object.fromEntries(named)).toEqual({
      "/api/v1/asks/ask-1": "initial",
      "/api/v1/issues/CORE-1/summary": "initial",
      "/api/v1/issues/CORE-2/summary": "initial",
      "/api/v1/references/questions": "initial",
    });

    // The editor has opened: the scope closes a quiet wait after those reads, and a reference the
    // author writes now is read as any mount outside a scope is.
    await tick(READ_SCOPE_QUIET_MS * 2);
    act(() => {
      editors[0]?.references?.onKeys(
        plain(["#q2", "CORE-2", "CORE-3", "dispatch://CORE-1/artifact/design"])
      );
    });
    await waitFor(() => expect(named.get("/api/v1/issues/CORE-3/summary")).toBe("background"));
  } finally {
    realClock();
    view.unmount();
  }
});

test("an editor whose text cites nothing lets the page's scope go as it opens", async () => {
  jest.useFakeTimers();
  const { probe, queryClient } = pageLoad();
  const fake = fakeDocumentRuntime();
  const letGo = fake.holdBuilds();
  const { editors, sync, view } = renderProofDocument({ fake: readingText(fake, ""), queryClient });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await tick(READ_SCOPE_QUIET_MS * 2);
    expect(await probe("CORE-10")).toBe("initial");
    await act(async () => {
      letGo();
      await settle();
    });
    // It offered nothing, and has opened all the same.
    await tick(READ_SCOPE_QUIET_MS * 2);
    expect(await probe("CORE-11")).toBe("background");
  } finally {
    realClock();
    view.unmount();
  }
});

test("an editor that fails to load lets the page's scope go", async () => {
  jest.useFakeTimers();
  const { probe, queryClient } = pageLoad();
  const fake = fakeDocumentRuntime({ text: TEXT });
  const failing = Promise.withResolvers<EditorHandle>();
  const { sync, view } = renderProofDocument({
    fake: { ...fake, runtime: { ...fake.runtime, createEditor: () => failing.promise } },
    queryClient,
  });

  try {
    await sync();
    await tick(READ_SCOPE_QUIET_MS * 2);
    expect(await probe("CORE-10")).toBe("initial");
    await act(async () => {
      failing.reject(new Error("the editor's code did not load"));
      await settle();
    });
    expect(within(view.container).getByRole("alert").textContent).toContain(
      "the editor's code did not load"
    );
    await tick(READ_SCOPE_QUIET_MS * 2);
    expect(await probe("CORE-11")).toBe("background");
  } finally {
    realClock();
    view.unmount();
  }
});

test("an admission refused as outside the Proof schema lets the page's scope go", async () => {
  jest.useFakeTimers();
  const refusal = Promise.withResolvers<ArtifactText>();
  const getArtifactText = spyOn(api, "getArtifactText").mockImplementation(() => refusal.promise);
  const { probe, queryClient } = pageLoad();
  const { connections, view } = renderProofDocument({ queryClient });

  try {
    await act(async () => {
      refusal.reject(new ApiError(409, { code: "DOC_SCHEMA", error: "outside the Proof schema" }));
      await settle();
    });
    expect(within(view.container).getByText("outside the Proof schema")).toBeInTheDocument();
    expect(connections).toHaveLength(0);
    await tick(READ_SCOPE_QUIET_MS * 2);
    expect(await probe("CORE-11")).toBe("background");
  } finally {
    realClock();
    view.unmount();
    getArtifactText.mockRestore();
  }
});

test("a socket refused as outside the Proof schema lets the page's scope go, and what the page admits again holds none", async () => {
  jest.useFakeTimers();
  const { probe, queryClient } = pageLoad();
  const { connections, refuse, view } = renderProofDocument({ queryClient });

  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    await tick(READ_SCOPE_QUIET_MS * 2);
    expect(await probe("CORE-10")).toBe("initial");
    act(() => refuse());
    // The page reads the text again on its own and opens another connection.
    await waitFor(() => expect(connections).toHaveLength(2));
    await tick(READ_SCOPE_QUIET_MS * 2);
    expect(await probe("CORE-11")).toBe("background");
  } finally {
    realClock();
    view.unmount();
  }
});

test("a live editor opening behind a past version holds no scope", async () => {
  await warmMarkdownRenderer();
  jest.useFakeTimers();
  const { probe, queryClient } = pageLoad();
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  queryClient.setQueryData(["artifact", artifact.id, "version", 1], {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown: TEXT,
    markdown_tree: displayTree(TEXT),
    named: false,
    number: 1,
    summary: null,
  });
  const fake = fakeDocumentRuntime({ text: TEXT });
  const { editors, sync, view } = renderProofDocument({ fake, queryClient, version: 1 });
  let letGo = () => {};

  try {
    // The past version's editor opens; the live one keeps building behind it, hidden.
    await waitFor(() => expect(editors).toHaveLength(1));
    letGo = fake.holdBuilds();
    await sync();
    await waitFor(() => expect(editors).toHaveLength(2));
    await tick(READ_SCOPE_QUIET_MS * 2);
    expect(await probe("CORE-10")).toBe("background");
  } finally {
    realClock();
    view.unmount();
    letGo();
  }
});

test("an editor unmounted while it opens lets the page's scope go", async () => {
  jest.useFakeTimers();
  const { probe, queryClient } = pageLoad();
  const fake = fakeDocumentRuntime({ text: TEXT });
  const letGo = fake.holdBuilds();
  const { sync, view } = renderProofDocument({ fake, queryClient });
  let mounted = true;

  try {
    await sync();
    await tick(READ_SCOPE_QUIET_MS * 2);
    expect(await probe("CORE-10")).toBe("initial");
    view.unmount();
    mounted = false;
    await tick(READ_SCOPE_QUIET_MS * 2);
    expect(await probe("CORE-11")).toBe("background");
  } finally {
    realClock();
    if (mounted) view.unmount();
    letGo();
  }
});
