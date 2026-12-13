import { beforeAll, expect, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import {
  environmentManager,
  QueryClient,
  QueryClientProvider,
  useQueryClient,
} from "@tanstack/react-query";
import { act, cleanup, render, renderHook, screen } from "@testing-library/react";
import {
  createElement,
  type ReactNode,
  StrictMode,
  useEffect,
  useLayoutEffect,
  useMemo,
  useState,
} from "react";
import { flushSync } from "react-dom";
import {
  MemoryRouter,
  Navigate,
  type NavigateFunction,
  Route,
  Routes,
  useLocation,
  useNavigate,
} from "react-router-dom";

import { tick } from "../../__tests__/fake-clock";
import { page, session } from "../../__tests__/registry-page";
import { seedChunk, statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import type { Actor, Agent } from "../../api/types";
import { type AgentText, useAgentText } from "../refs/AgentName";
import {
  AGENT_REGISTRY_POLL_MS,
  AgentRegistryPoller,
  type AgentRow,
  DraftNaming,
  namesValues,
} from "../refs/agent-registry";
import { readAgentStates } from "../refs/agent-registry-store";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { POST_MARK_WORDS, type PostDeletion } from "../refs/post-marks";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { drawnLine, firstLineOf } from "./first-line";
import { type LineNames, oneLineCut, referenceStandIns, useIssueNames } from "./one-line";
import { NODE_TYPE_NAMES } from "./page-words";
import { lineNamesOf, Publisher, publishedNames } from "./projection-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** A face that draws every character 7 px wide, so each budget below is a sum a reader can
 *  check by hand. */
const widthOf = (text: string) => text.length * 7;

/** The line a row `room` px wide draws of `text`, with nothing beside it. */
function alone(text: string, room: number) {
  return oneLineCut({ after: 0, before: 0, room, text, widthOf });
}

/** What a page on the issue `KEY-1` that published `named` names a plain line's references by
 *  (`lineNamesOf`). */
const published = (named?: Parameters<typeof lineNamesOf>[1]) => lineNamesOf("KEY-1", named);

/**
 * R1, R14: a Contents entry draws its node's first line on one line, and no entry truncates a
 * word, at every width the pane is drawn at. The cut is made in pixels,
 * against the room the entry's own box leaves the line, so the ellipsis is part of what has to
 * fit.
 */
test("a one-line row cuts its first line at a word to the pixels it has, never inside one", () => {
  // Short enough: the whole line, and no ellipsis, since nothing was cut.
  expect(alone("Short enough.", 200)).toEqual({
    cut: false,
    line: "Short enough.",
    sentence: true,
    under: false,
    wraps: false,
  });

  // A sentence that ends inside the room ends the line, as it does on a row that wraps, and
  // says the text carries on.
  expect(alone("One sentence. And another.", 200)).toEqual({
    cut: true,
    line: "One sentence.",
    sentence: true,
    under: false,
    wraps: false,
  });

  // A whole sentence is drawn with no ellipsis after its own mark (`drawnLine`), so none is
  // counted: the sentence fits a room its 13 characters fill, where its ellipsis would not.
  expect(alone("One sentence. And another.", 13 * 7 + 1).line).toBe("One sentence.");

  // Longer than the room: the line ends at the last word whose run and ellipsis fit, so the
  // stored text carries on at a word break. 169 px less the pixel kept for rounding is 24
  // characters: "The page draws the" and its ellipsis are 19, "The page draws the whole" and
  // its are 25.
  const long = "The page draws the whole issue in one reading, with nothing lost.";
  const cut = alone(long, 169);
  expect(cut).toEqual({
    cut: true,
    line: "The page draws the",
    sentence: false,
    under: false,
    wraps: false,
  });
  expect(long.charAt(cut.line.length)).toBe(" ");

  // The ellipsis is counted: a run that fits only without it is one word too long.
  expect(alone(long, 8 * 7 + 1).line).toBe("The");
  expect(alone(long, 9 * 7 + 1).line).toBe("The page");

  // An empty text draws an empty line.
  expect(alone("", 100)).toEqual({
    cut: false,
    line: "",
    sentence: false,
    under: false,
    wraps: false,
  });
});

/**
 * The parts beside the line take from it: what stands before it (`before`) and after it
 * (`after`). Where they leave it less than its first word, it goes on a line of its own under
 * them, which only `after` still takes from: an entry that kept it beside them would draw it
 * 0 px wide, and hide the parts after it past its own edge. The Contents list passes every part
 * of its row as `before`, so a line under the row has the row's whole width at its indent.
 */
test("a one-line row's first line goes under its other words where they leave it no word", () => {
  const long = "Does the fold open to the frontier on a phone too?";
  // 300 px, 200 before and 60 after: 39 px beside them, the pixel for rounding kept, and
  // "Does…" is 35.
  expect(oneLineCut({ after: 60, before: 200, room: 300, text: long, widthOf })).toEqual({
    cut: true,
    line: "Does",
    sentence: false,
    under: false,
    wraps: false,
  });
  // 230 before leaves 9 px, which holds no word: the line goes under, where it has
  // 300 - 60 - 1 = 239 px, which is 34 characters, and "Does the fold open to the frontier"
  // with its ellipsis is 35.
  expect(oneLineCut({ after: 60, before: 230, room: 300, text: long, widthOf })).toEqual({
    cut: true,
    line: "Does the fold open to the",
    sentence: false,
    under: true,
    wraps: false,
  });
  // Parts before it as wide as the row itself send it under too, where it is drawn whole.
  expect(oneLineCut({ after: 0, before: 400, room: 400, text: long, widthOf })).toEqual({
    cut: false,
    line: long,
    sentence: true,
    under: true,
    wraps: false,
  });
});

/**
 * A first word no line of the row holds - a path, a URL - is drawn whole and wraps inside
 * itself: the row's box cutting its tail would cut inside a word, which is the one thing R1
 * bans, and `firstLineOf` has already held a token longer than its own limit to that limit.
 */
test("a first word no line of the row holds is drawn whole, wrapping inside itself", () => {
  const path = `${"a".repeat(60)}/b.ts and the words after it.`;
  expect(oneLineCut({ after: 0, before: 100, room: 200, text: path, widthOf })).toEqual({
    cut: true,
    line: `${"a".repeat(60)}/b.ts`,
    sentence: false,
    under: true,
    wraps: true,
  });
  expect(alone("a".repeat(40), 100)).toEqual({
    cut: false,
    line: "a".repeat(40),
    sentence: false,
    under: true,
    wraps: true,
  });
});

/**
 * The tester's F20: a plain line the page draws is no link, so it names each reference in plain
 * words, as the node's row in the outline names it - a block as its chip names it, an issue by
 * its key alone, and a whole document by the page's word for one - and drops a typed block's source
 * line, which is markup and no word of the text. No address, block id or fence is left.
 */
test("a plain line names each reference and drops a typed block's source line", () => {
  const block = "dispatch://KEY-1/spec#b-r1";
  const text = [
    ":::requirement{#r1}",
    `The page cites ${block}, dispatch://KEY-1 and dispatch://KEY-1/artifact/notes.`,
  ].join("\n");
  const references = referenceStandIns(
    published({
      lines: new Map([[block, "the whole issue"]]),
      names: new Map([["dispatch://KEY-1", "The first issue"]]),
    })
  );
  const line = references.named(references.standIn(text));
  expect(line).toBe(`The page cites the whole issue, KEY-1 and ${NODE_TYPE_NAMES.document}.`);
  for (const mark of [":::", "#b-", "dispatch://"]) {
    expect(line).not.toContain(mark);
  }
});

// A plain line holds no markup, so it writes an issue the page published a name for by its key
// alone, with no status mark and no title, where the node's row in the outline draws the mark
// before the key (`rowReferenceWords`): by its own address, a tab of its page, which reads as the
// issue, and a bare key alike. One the page published no name for - it has not answered, or is
// gone - reads as the words its author wrote, as the row draws it.
test("a plain line writes a named issue by its key alone, with no title, and an unnamed one as written", () => {
  const references = referenceStandIns(
    published({ names: new Map([["dispatch://KEY-7", "The new issue page"]]) })
  );
  const line = references.named(
    references.standIn(
      "See dispatch://KEY-7, dispatch://KEY-7/plan, KEY-7 and dispatch://KEY-9 first."
    )
  );
  expect(line).toBe("See KEY-7, KEY-7, KEY-7 and dispatch://KEY-9 first.");
  expect(line, "the line writes the issue's title").not.toContain("The new issue page");
});

// R8: a reference the page published no name for - another issue's comment it has not answered
// for, or answered is gone - reads as the words its author wrote, as the row draws it, and never
// as its short form ("OTHER-1 comment"), which names no one comment.
test("a reference the page published no name for reads as written, never as its short form", () => {
  const gone = "dispatch://OTHER-1/comment/0f8e2c3a-6b1d-4e5f-9a7c-2d3e4f5a6b7c";
  const references = referenceStandIns(published());
  const line = references.named(
    drawnLine(firstLineOf(references.standIn(`It follows ${gone} closely. Then more.`)))
  );
  expect(line).toBe(`It follows ${gone} closely.`);
  expect(line).not.toContain("OTHER-1 comment");
});

// A bare key is a reference where the page named an issue for it (`knownIssueKeys`), as the row
// links one, and reads as its key alone; a key the page named nothing for is the words it is.
test("a bare key the page named an issue for reads as its key alone", () => {
  const references = referenceStandIns(
    published({ names: new Map([["dispatch://KEY-7", "The new issue page"]]) })
  );
  expect(references.named(references.standIn("Ask KEY-7 first, not KEY-9."))).toBe(
    "Ask KEY-7 first, not KEY-9."
  );
});

// A block reads as its chip names it in the row (`chipName`): its line, cut at a word to a chip's
// 32 characters with its ellipsis.
test("a plain line names a block as its chip names it", () => {
  const block = "dispatch://KEY-1/spec#b-r3";
  const references = referenceStandIns(
    published({ lines: new Map([[block, "Every address in a node's words is drawn by its name"]]) })
  );
  expect(references.named(references.standIn(`Keep ${block} as it is.`))).toBe(
    "Keep Every address in a node's words… as it is."
  );
});

// R1: a plain line writes no issue's title, so a title however long takes none of `firstLineOf`'s
// 100 characters: the line is its author's sentence whole, with the key alone in the reference's
// place, where the key and this title would pass the limit inside the title.
test("a long title takes no part in a plain line, which keeps its sentence whole", () => {
  const title = `The new issue page ${"draws a line ".repeat(8)}whole`;
  const references = referenceStandIns(
    published({ names: new Map([["dispatch://KEY-7", title]]) })
  );
  const line = references.named(
    drawnLine(firstLineOf(references.standIn("Read dispatch://KEY-7 before the rest.")))
  );
  expect(line).toBe("Read KEY-7 before the rest.");
  expect(line, "the line is cut").not.toContain("…");
});

/**
 * The tester's F20 on a line the page cuts: a reference is named only after the cut, so its
 * name's marks take no part in it. A statement's name opens with its label ("R2."), which read as
 * a sentence end would end the line inside the name; the limit falls at a space and never inside
 * a word of the name; and a reference counts against `firstLineOf`'s 100 characters as its
 * name's characters, which are what the line draws, not its address's.
 */
test("a line is cut with each reference still unnamed, and each is named after the cut", () => {
  const block = "dispatch://KEY-1/spec#b-r2";
  const names = published({
    lines: new Map([[block, "R2. Every address"]]),
    names: new Map([
      ["dispatch://KEY-2", "Two"],
      ["dispatch://KEY-3", "Three"],
    ]),
  });
  const lineOf = (text: string) => {
    const references = referenceStandIns(names);
    return references.named(drawnLine(firstLineOf(references.standIn(text))));
  };

  // The name's label ends no sentence: the line ends where its author's sentence does.
  expect(lineOf(`Keep ${block} and dispatch://KEY-2 whole. Then more.`)).toBe(
    "Keep R2. Every address and KEY-2 whole."
  );
  // 73 characters, the name's 17 and " says." are 96, so the sentence is the line; its address's
  // 26 characters would make it 105, and cut it inside the sentence.
  const before = `${"word ".repeat(14)}as `;
  expect(lineOf(`${before}${block} says. Then more.`)).toBe(`${before}R2. Every address says.`);
  // 88 characters and the name pass the limit inside the name. Each word of a name is its own
  // token, so the limit cuts at the last of the name's own spaces inside it, after "Every", and
  // never inside a word: the line keeps the words of the name that fit, with its ellipsis, rather
  // than end before the whole name.
  const long = `${"word ".repeat(17)}as`;
  expect(lineOf(`${long} ${block} says, and more words follow.`)).toBe(`${long} R2. Every…`);

  // One holder stands in for the references of several texts, each by tokens of its own.
  const references = referenceStandIns(names);
  const first = references.standIn(`See ${block}.`);
  const second = references.standIn("Ask dispatch://KEY-3 first.");
  expect(references.named(`${first} ${second}`)).toBe("See R2. Every address. Ask KEY-3 first.");
});

// R1 and R5: a plain line draws its author's words as they wrote them, with each reference named.
// A reference stands in by a private-use character while the line is cut, and a text may hold
// that character of its own: an icon a reader pasted from a terminal or an icon font is one
// (U+E000 to U+F8FF). Found by the tester on a running build at 0058727e, where a comment that
// read "<U+E000> dispatch://ACME-7 then" drew its Contents entry as "ACME-7 ACME-7…":
// the author's own character was drawn as the reference's name.
test("a private-use character the author wrote is drawn as written, never as a reference's name", () => {
  const references = referenceStandIns(
    published({ names: new Map([["dispatch://KEY-2", "Two"]]) })
  );
  const text = "\ue000 marks dispatch://KEY-2 here, and \ue001 is the next icon.";
  expect(references.named(references.standIn(text))).toBe(
    "\ue000 marks KEY-2 here, and \ue001 is the next icon."
  );
});

// R1 and R3: a line cut inside its sentence draws one ellipsis. A name the page gives a statement
// is cut by `chipWords` and so can end with its own ellipsis, and a cut that falls at the space
// right after the name drew a second one. Found by the tester on a running build at
// 0058727e, where a comment that read "Does it hold, as dispatch://ACME-1/spec#b-r-home
// says? I think so." drew its entry in the Outline sheet as "Does it hold, as R5. A spec node
// shows the……".
test("a line cut right after a name that ends with an ellipsis draws one ellipsis", () => {
  const block = "dispatch://KEY-1/spec#b-r2";
  const references = referenceStandIns(
    published({ lines: new Map([[block, "R2. Every address…"]]) })
  );
  // 78 characters, then the name's 18: the space after it is the last one inside the limit.
  const before = `${"word ".repeat(15)}as `;
  const text = `${before}${block} says the rest of it, and more words follow on.`;
  const line = references.named(drawnLine(firstLineOf(references.standIn(text))));
  expect(line.startsWith(`${before}R2. Every address`), `the line is ${line}`).toBe(true);
  expect(line, "the line draws two ellipses").not.toContain("……");
});

// R1: a line cut inside its sentence draws its ellipsis whatever its last character, so a cut
// right after a name that ends with a full stop - the last word of a sentence the name quotes -
// still says the author's sentence carries on. Only a name that ends with an ellipsis of its own
// draws no second one.
test("a line cut right after a name that ends with a full stop still draws its ellipsis", () => {
  const block = "dispatch://KEY-1/spec#b-r2";
  const references = referenceStandIns(
    published({ lines: new Map([[block, "R2. Every address."]]) })
  );
  // 78 characters, then the name's 18: the space after it is the last one inside the limit.
  const before = `${"word ".repeat(15)}as `;
  const text = `${before}${block} says the rest of it, and more words follow on.`;
  expect(references.named(drawnLine(firstLineOf(references.standIn(text))))).toBe(
    `${before}R2. Every address.…`
  );
});

// R1 and R3: a run cut at a word inside the line is measured as it is drawn. Where the author's
// own ellipsis ends it, it is drawn with no second, so it fits the pixels it takes with one:
// "Hold on, wait…" is 14 characters, 98 px, inside the 99 px a 100 px row leaves it, where
// "Hold on, wait……" would be 105 px and the line would end a word sooner.
test("a run that ends with the author's own ellipsis is measured with that one alone", () => {
  expect(alone("Hold on, wait… then the rest of the line runs on and on.", 100)).toEqual({
    cut: true,
    line: "Hold on, wait…",
    sentence: false,
    under: false,
    wraps: false,
  });
});

/** One session the agent registry lists as live under `title`, which the listener last heard at
 *  `lastSeen`, as `GET /api/v1/agents` lists it. */
function listed(sessionId: string, title: string, lastSeen: number): Agent {
  return {
    capabilities: [],
    dir: "/w",
    host: "host",
    last_activity: null,
    last_seen: lastSeen,
    machine_id: "host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "live",
    title,
  };
}

/** The plain line "See `reference`." as a line drawn on `lineNames` names it. */
function line(lineNames: LineNames, reference: string): string {
  const references = referenceStandIns(lineNames);
  return references.named(references.standIn(`See ${reference}.`));
}

// A plain line's names are read once for every Contents entry, every sentence of the summary
// and every group of the Spec view, and each is built again where they change. The page's rule
// for an author is made anew at every poll of the agent registry, while a plain line reads it
// only for a post's author, which its citation names, and the actor of a deleted post
// (`rowReferenceNames`), so a poll that names every such actor as the last one did - a live agent
// heard again, nothing renamed - hands on the same names, and one that renames such an actor
// hands on new names, which name it anew.
test("a plain line's names are kept while a registry poll names the deleted posts' actors alike", () => {
  const writer = "writer-session";
  const helper = "helper-session";
  const comment = "dispatch://KEY-1/comment/c-deleted";
  const by: Actor = { id: writer, kind: "session" };
  const deleted = new Map<string, PostDeletion>([[comment, { at: "2026-11-05T10:00:00Z", by }]]);
  // The page publishes the deleted comment with its author and its delete, as its batched read
  // does.
  const cited = new Map([[comment, { author: { id: helper, kind: "session" } }]]);
  const published = publishedNames(new Map([[comment, ""]]), { cited, deleted });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const poll = (agents: readonly Agent[]) =>
    seedChunk(client, namesValues({ sessions: [writer, helper] }), agents);
  poll([listed(writer, "Planner", 1), listed(helper, "Helper", 1)]);
  const names = renderHook(() => useIssueNames("KEY-1"), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(
        QueryClientProvider,
        { client },
        createElement(
          ReferenceNamesProvider,
          null,
          createElement(Publisher, { published }),
          children
        )
      ),
  });
  try {
    const first = names.result.current;
    expect(line(first, comment)).toBe(
      `See KEY-1 · comment by Helper · ${POST_MARK_WORDS.deleted_by} Planner.`
    );
    // A poll that answers the registry anew: the helper, still live, was heard again.
    act(() => {
      poll([listed(writer, "Planner", 1), listed(helper, "Helper", 2)]);
    });
    expect(names.result.current).toBe(first);
    // A poll that renames the deleted comment's actor.
    act(() => {
      poll([listed(writer, "Reviewer", 1), listed(helper, "Helper", 2)]);
    });
    expect(names.result.current).not.toBe(first);
    expect(line(names.result.current, comment)).toBe(
      `See KEY-1 · comment by Helper · ${POST_MARK_WORDS.deleted_by} Reviewer.`
    );
  } finally {
    names.unmount();
  }
});

/** A comment of the issue `CORE-1`, which the lines below cite. */
const CITED = "dispatch://CORE-1/comment/c-1";

/** What the page's batched read publishes of `CITED` when `author` wrote it
 *  (`ReferenceNameReading.cited`). */
function citedBy(author: string) {
  return publishedNames(new Map([[CITED, ""]]), {
    cited: new Map([[CITED, { author: { id: author, kind: "session" } }]]),
  });
}

/** `citedBy` for each author a row's page publishes, one value each, as a publisher's value
 *  stands while its read does. */
const CITED_BY = { "s-1": citedBy("s-1"), "s-3": citedBy("s-3") };

/** `children` under the page's names store, on a page that publishes `CITED` by `author`. */
function citedPage(author: keyof typeof CITED_BY, ...children: ReactNode[]): ReactNode {
  return createElement(
    ReferenceNamesProvider,
    null,
    createElement(Publisher, { published: CITED_BY[author] }),
    ...children
  );
}

/** Each drawn line's fold, by the line's test id: what a press on the twisty of the entry above
 *  it sets. */
type Folds = Map<string, (folded: boolean) => void>;

/**
 * The line `draw` names, drawn once for each `draw` and kept while it stands, as the Contents pane
 * keeps its rows (`IssueContents.tsx`), so only a new `draw` - its host's new names - names its
 * author again. It folds by its own state, as an entry folded above it does there, so a fold and
 * an unfold draw it again in a render of its own, without its host's.
 */
function KeptLine({
  draw,
  folds,
  testId,
}: {
  readonly draw: () => string;
  readonly folds: Folds;
  readonly testId: string;
}): ReactNode {
  const [folded, setFolded] = useState(false);
  useEffect(() => {
    folds.set(testId, setFolded);
    return () => {
      folds.delete(testId);
    };
  }, [folds, testId]);
  const drawn = useMemo(() => (folded ? "" : draw()), [draw, folded]);
  return createElement("p", { "data-testid": testId }, drawn);
}

/** The issue page's host of its lines, as `ContentsSlot` is: the page's names (`useIssueNames`),
 *  and a line citing `CITED` kept on them. */
function IssueLine({ folds }: { readonly folds: Folds }): ReactNode {
  const lineNames = useIssueNames("CORE-1");
  const draw = useMemo(() => () => line(lineNames, CITED), [lineNames]);
  return createElement(KeptLine, { draw, folds, testId: "issue" });
}

/** A draft's host of its line, as a draft's reference pill is (`draft-pills.tsx`): the text of a
 *  draft that cites the session `cites`, and a line naming that session kept on it. */
function DraftLine({ cites, folds }: { readonly cites: string; readonly folds: Folds }): ReactNode {
  const text = useAgentText(cites);
  const draw = useMemo(() => () => text.author({ id: cites, kind: "session" }), [cites, text]);
  return createElement(KeptLine, { draw, folds, testId: "draft" });
}

test("the route changes inside the issue page: a line kept on the page's names names its cited author again, so the next poll reads that session and its rename reaches the line", async () => {
  let agents = [session("s-1", { title: "Reviewer" })];
  const view = page(() => agents);
  try {
    await view.show(citedPage("s-1", createElement(IssueLine, { folds: new Map() })));
    expect(screen.getByTestId("issue").textContent).toBe("See CORE-1 · comment by Reviewer.");
    await view.navigate("/issues/CORE-1/asks/a-1");
    await tick(0);
    const before = view.reads.length;
    agents = [session("s-1", { title: "Release bot" })];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.slice(before).map(({ sessions }) => sessions)).toEqual([["s-1"]]);
    expect(screen.getByTestId("issue").textContent).toBe("See CORE-1 · comment by Release bot.");
  } finally {
    view.end();
  }
});

test("the page's names read where no line is drawn, as a closed reference list reads them, name no cited author for the states read, before or after a route change", async () => {
  const view = page(() => [session("s-1")]);
  function ClosedList(): ReactNode {
    useIssueNames("CORE-1");
    return null;
  }
  try {
    await view.show(citedPage("s-1", createElement(ClosedList)));
    await view.navigate("/issues/CORE-1/asks/a-1");
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toEqual([]);
  } finally {
    view.end();
  }
});

/** What a row's steps set of its page: who wrote `CITED`, as the page publishes it, whether the
 *  issue's line is mounted, and whether the draft is, with the session it cites. */
interface Scene {
  readonly author: keyof typeof CITED_BY;
  readonly draft: { readonly cites: "s-4" | "s-5"; readonly mounted: boolean };
  readonly issue: boolean;
}

const NOTHING_DRAWN: Scene = {
  author: "s-1",
  draft: { cites: "s-4", mounted: false },
  issue: false,
};

/** Sets the scene a `Stage` draws. */
interface StageControl {
  set?: (scene: Scene) => void;
}

/** A row's page: the issue's line at the issue's routes, and the draft at every route, under
 *  `DraftNaming` as a draft's pills are. The scene is the stage's own state, so a step sets it
 *  inside `act`, as it sets a fold. */
function Stage({
  control,
  folds,
}: {
  readonly control: StageControl;
  readonly folds: Folds;
}): ReactNode {
  const [{ author, draft, issue }, setScene] = useState(NOTHING_DRAWN);
  useEffect(() => {
    control.set = setScene;
  }, [control]);
  return citedPage(
    author,
    createElement(
      Routes,
      null,
      createElement(Route, {
        element: issue ? createElement(IssueLine, { folds }) : null,
        path: "/issues/CORE-1/*",
      }),
      createElement(Route, { element: null, path: "*" })
    ),
    draft.mounted
      ? createElement(
          DraftNaming.Provider,
          { value: JSON.stringify([draft.cites]) },
          createElement(DraftLine, { cites: draft.cites, folds })
        )
      : null
  );
}

/** A step of a row: a line mounted, unmounted, folded or unfolded, or the source of its names
 *  changed - the page publishes `CITED` by its other author, or the draft cites its other
 *  session - or the page's route moved. */
type Step =
  | `${"fold" | "mount" | "source" | "unfold" | "unmount"} ${"draft" | "issue"}`
  | `to ${"/agents" | "/issues/CORE-1" | "/issues/CORE-1/asks/a-1"}`;

/** What a row's page draws as it runs, and the sessions a states read may name: those the
 *  issue's line drew since the route last changed, which the page keeps, and those the draft drew
 *  in its naming generation, which leave with it (`DraftNaming`). */
interface Lifetime {
  drafted: Set<string>;
  readonly folded: { draft: boolean; issue: boolean };
  kept: Set<string>;
  route: string;
  scene: Scene;
}

const onIssuePage = (route: string) =>
  route === "/issues/CORE-1" || route.startsWith("/issues/CORE-1/");

/** The session each line draws now: none where it is not drawn, or folded. */
function drawnOf({ folded, route, scene }: Lifetime): {
  readonly draft: string | undefined;
  readonly issue: string | undefined;
} {
  return {
    draft: scene.draft.mounted && !folded.draft ? scene.draft.cites : undefined,
    issue: scene.issue && onIssuePage(route) && !folded.issue ? scene.author : undefined,
  };
}

/** Takes `step` on the page, inside `act`, and moves `life` with it. */
async function take(
  step: Step,
  life: Lifetime,
  {
    control,
    folds,
    navigate,
  }: {
    readonly control: StageControl;
    readonly folds: Folds;
    readonly navigate: (to: string) => Promise<void>;
  }
): Promise<void> {
  const { scene } = life;
  const show = async (next: Scene) => {
    life.scene = next;
    await act(async () => {
      control.set?.(next);
    });
  };
  const fold = async (which: "draft" | "issue", folded: boolean) => {
    const set = folds.get(which);
    if (set === undefined) throw new Error(`${step}: the ${which} line is not drawn`);
    life.folded[which] = folded;
    await act(async () => {
      set(folded);
    });
  };
  switch (step) {
    case "mount issue":
      await show({ ...scene, issue: true });
      break;
    case "unmount issue":
      life.folded.issue = false;
      await show({ ...scene, issue: false });
      break;
    case "source issue":
      await show({ ...scene, author: scene.author === "s-1" ? "s-3" : "s-1" });
      break;
    case "mount draft":
      await show({ ...scene, draft: { ...scene.draft, mounted: true } });
      break;
    case "unmount draft":
      life.folded.draft = false;
      await show({ ...scene, draft: { ...scene.draft, mounted: false } });
      break;
    case "source draft":
      await show({
        ...scene,
        draft: { ...scene.draft, cites: scene.draft.cites === "s-4" ? "s-5" : "s-4" },
      });
      break;
    case "fold issue":
    case "fold draft":
      await fold(step === "fold issue" ? "issue" : "draft", true);
      break;
    case "unfold issue":
    case "unfold draft":
      await fold(step === "unfold issue" ? "issue" : "draft", false);
      break;
    default:
      life.route = step.slice("to ".length);
      // The issue's line leaves with the issue's page, and comes back with it unfolded.
      if (!onIssuePage(life.route)) life.folded.issue = false;
      await navigate(life.route);
  }
  // What each line draws now joins what a read may name, which starts again at a route change,
  // and for the draft at each of its naming generations too.
  const moved = step.startsWith("to ");
  if (moved) life.kept = new Set();
  if (moved || step === "mount draft" || step === "unmount draft" || step === "source draft") {
    life.drafted = new Set();
  }
  const { draft, issue } = drawnOf(life);
  if (issue !== undefined) life.kept.add(issue);
  if (draft !== undefined) life.drafted.add(draft);
}

const LIFETIMES: readonly (readonly [string, readonly Step[]])[] = [
  [
    "a folded line unfolded after a move inside the issue page",
    ["mount issue", "fold issue", "to /issues/CORE-1/asks/a-1", "unfold issue"],
  ],
  [
    "a line folded and unfolded at one route, folded across a move and back, then unfolded",
    [
      "mount issue",
      "fold issue",
      "unfold issue",
      "fold issue",
      "to /issues/CORE-1/asks/a-1",
      "to /issues/CORE-1",
      "unfold issue",
    ],
  ],
  [
    "a folded line whose page publishes another author, unfolded, and its page left and opened again",
    [
      "mount issue",
      "fold issue",
      "source issue",
      "unfold issue",
      "to /agents",
      "to /issues/CORE-1",
      "fold issue",
      "source issue",
      "unfold issue",
    ],
  ],
  [
    "a draft that cites another session, folds and unfolds, and is closed and opened again",
    [
      "mount draft",
      "source draft",
      "fold draft",
      "unfold draft",
      "unmount draft",
      "mount draft",
      "fold draft",
      "source draft",
      "unfold draft",
    ],
  ],
  [
    "a draft folded and unfolded across moves to other pages",
    [
      "mount draft",
      "fold draft",
      "to /issues/CORE-1/asks/a-1",
      "unfold draft",
      "to /agents",
      "fold draft",
      "to /issues/CORE-1",
      "unfold draft",
      "unmount draft",
    ],
  ],
  [
    "a line and a draft folded across a move, unfolded, and mounted and unmounted around moves",
    [
      "mount issue",
      "mount draft",
      "fold issue",
      "fold draft",
      "to /issues/CORE-1/asks/a-1",
      "unfold draft",
      "unfold issue",
      "unmount issue",
      "to /issues/CORE-1",
      "mount issue",
      "source issue",
      "unmount draft",
      "fold issue",
      "to /agents",
      "mount draft",
    ],
  ],
  [
    "a line mounted and unmounted at the issue's routes and away from them",
    [
      "mount issue",
      "to /agents",
      "mount draft",
      "to /issues/CORE-1",
      "unmount issue",
      "to /issues/CORE-1/asks/a-1",
      "mount issue",
      "fold issue",
      "unmount issue",
      "mount issue",
    ],
  ],
  [
    "a draft whose line is folded while its source changes, then unfolded and closed beside a drawn line",
    ["mount issue", "mount draft", "fold draft", "source draft", "unfold draft", "unmount draft"],
  ],
];

// The naming lifetime of a page's text names (`useAgentTitles`), step by step: a session a line
// draws is held in the page's set whichever component's render named it - the host's, or a line's
// own, as a fold's is - so the poll after each step reads it and the line shows its new title;
// and the set holds only what was drawn since the route last changed, and of a draft, only what
// it drew in its naming generation. Each step renames every session before that poll.
test.each(
  LIFETIMES.flatMap(([row, steps]) =>
    ["", ", under StrictMode"].map((mode) => [row, mode, steps] as const)
  )
)(
  "after each step, the next poll reads every session a line draws, and the page's reads name no session undrawn since the last route change: %s%s",
  async (_row, mode, steps) => {
    let renames = 0;
    const title = (sessionId: string) => `${sessionId}, renamed ${renames} times`;
    const view = page(() =>
      ["s-1", "s-3", "s-4", "s-5"].map((id) => session(id, { title: title(id) }))
    );
    const control: StageControl = {};
    const folds: Folds = new Map();
    const life: Lifetime = {
      drafted: new Set(),
      folded: { draft: false, issue: false },
      kept: new Set(),
      route: "/issues/CORE-1",
      scene: NOTHING_DRAWN,
    };
    try {
      const stage = createElement(Stage, { control, folds });
      await view.show(mode === "" ? stage : createElement(StrictMode, null, stage));
      for (const [at, step] of steps.entries()) {
        const after = `after ${steps.slice(0, at + 1).join(", ")}`;
        const from = view.reads.length;
        await take(step, life, { control, folds, navigate: view.navigate });
        await tick(0);
        renames += 1;
        const polled = view.reads.length;
        await tick(AGENT_REGISTRY_POLL_MS);
        const { draft, issue } = drawnOf(life);
        const poll = view.reads[polled]?.sessions ?? [];
        expect(
          [issue, draft].filter((id) => id !== undefined && !poll.includes(id)),
          `${after}: drawn sessions the poll's read left out`
        ).toEqual([]);
        const named = new Set([...life.kept, ...life.drafted]);
        expect(
          [...new Set(view.reads.slice(from).flatMap(({ sessions }) => sessions))].filter(
            (id) => !named.has(id)
          ),
          `${after}: sessions read that no line drew since the route last changed`
        ).toEqual([]);
        if (issue !== undefined) {
          expect(screen.getByTestId("issue").textContent, after).toBe(
            `See CORE-1 · comment by ${title(issue)}.`
          );
        }
        if (draft !== undefined) {
          expect(screen.getByTestId("draft").textContent, after).toBe(title(draft));
        }
      }
    } finally {
      view.end();
    }
  }
);

/** React's switch for its warning about an update outside `act`, which Testing Library's own
 *  waits turn off while they let the page's tasks run. */
const reactGlobals = globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean };

/** A line that names, by the route it reads itself, `s-1` at the issue's page and `s-3` at the
 *  agents page, on the text of a host that reads no route and so stays as it is across a move:
 *  the line's render at the new route names its session in the host's naming generation of the
 *  route before, which the poller restarts only in its passive effect. */
function RoutedLine({ text }: { readonly text: AgentText }): ReactNode {
  const { pathname } = useLocation();
  const drawn = pathname === "/agents" ? "s-3" : "s-1";
  return createElement("p", { "data-testid": "routed" }, text.sessionText(drawn, undefined));
}

function RoutedHost(): ReactNode {
  const text = useAgentText("routed line");
  return createElement(RoutedLine, { text });
}

/** Navigates to `to` in its own passive effect, as `address-target.ts` moves the issue page. */
function NavigateInEffect({ to }: { readonly to: string }): ReactNode {
  const navigate = useNavigate();
  useEffect(() => {
    navigate(to);
  }, [navigate, to]);
  return null;
}

/** What a row's move takes: the router's `navigate`, and the start of the move the issue's page
 *  draws. */
interface MoveControl {
  navigate?: NavigateFunction;
  start?: () => void;
}

/** The issue's page, which draws `mover` once the move starts. */
function MoveStage({
  control,
  mover,
}: {
  readonly control: MoveControl;
  readonly mover: ReactNode;
}): ReactNode {
  const [moving, setMoving] = useState(false);
  const navigate = useNavigate();
  useEffect(() => {
    control.navigate = navigate;
    control.start = () => setMoving(true);
  }, [control, navigate]);
  return createElement(
    Routes,
    null,
    createElement(Route, { element: moving ? mover : null, path: "/issues/CORE-1" }),
    createElement(Route, { element: null, path: "*" })
  );
}

/** Reads an otherwise unnamed session at the new route's commit, while the poller holds the cut. */
function ReadStatesAtCommit({
  answer,
}: {
  readonly answer: (reading: Promise<readonly AgentRow[]>) => void;
}): ReactNode {
  const client = useQueryClient();
  const { pathname } = useLocation();
  useLayoutEffect(() => {
    if (pathname === "/agents") answer(readAgentStates(client, { sessions: ["s-9"] }));
  }, [answer, client, pathname]);
  return null;
}

/**
 * Calls `answer` with each states read sent from a move on, from the issue's page, where the
 * page drew `s-1` alone, to the agents page, where it draws `s-3` alone, once the read of the
 * agents page's set has answered. `atCommit`, drawn beside the page, can read at the new route's
 * commit, before the poller's passive restart. The issue's page draws `mover` to move, a
 * navigation at default priority from a passive effect, as the issue page's own moves and
 * redirects are; with no `mover`, the row navigates in `flushSync`, at the priority of a press.
 * The page runs on the real clock and the move outside `act`: `act` runs a commit's passive
 * effects before the microtasks its render queued, where a browser runs those of a commit at
 * default priority in a later task of React's scheduler, after those microtasks, as here.
 */
async function onMovedPage<Answer>(
  mover: ReactNode | undefined,
  answer: (reads: readonly (readonly string[])[]) => Answer | Promise<Answer>,
  atCommit: ReactNode = null
): Promise<Answer> {
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  const acting = reactGlobals.IS_REACT_ACT_ENVIRONMENT;
  reactGlobals.IS_REACT_ACT_ENVIRONMENT = false;
  const reads: (readonly string[])[] = [];
  const statesAnswer = statesOf([session("s-1"), session("s-3"), session("s-9")]);
  const states = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
    reads.push([...sessions]);
    return statesAnswer(sessions, roles);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const control: MoveControl = {};
  try {
    render(
      createElement(
        MemoryRouter,
        { initialEntries: ["/issues/CORE-1"] },
        createElement(
          QueryClientProvider,
          { client },
          createElement(AgentRegistryPoller),
          createElement(RoutedHost),
          createElement(MoveStage, { control, mover }),
          atCommit
        )
      )
    );
    await until(
      "the issue's page draws the title its states read answered for s-1",
      () => screen.queryByTestId("routed")?.textContent === "Title of s-1"
    );
    const before = reads.length;
    if (mover === undefined) flushSync(() => control.navigate?.("/agents"));
    else control.start?.();
    await until(
      "the agents page draws the title its read of s-3 alone answered",
      () =>
        reads.at(-1)?.join() === "s-3" &&
        screen.queryByTestId("routed")?.textContent === "Title of s-3"
    );
    return await answer(reads.slice(before));
  } finally {
    cleanup();
    reactGlobals.IS_REACT_ACT_ENVIRONMENT = acting;
    states.mockRestore();
    client.clear();
    environmentManager.setIsServer(() => wasServer);
  }
}

/** The navigation rows share the real poller, store and scheduler with reads at the new commit. */
function readsAfterMove(mover: ReactNode | undefined): Promise<readonly (readonly string[])[]> {
  return onMovedPage(mover, (reads) => reads);
}

/** Those of `reads` that name `s-1`, which only the issue's page drew. */
const namingRouteBefore = (reads: readonly (readonly string[])[]) =>
  reads.filter((sessions) => sessions.includes("s-1"));

// The page's set starts again at a route change, so no states read at the new route names a
// session that only the route before drew, however the move was made. A move at default priority
// commits the new route a task before the poller's passive effect restarts the set, and the
// line's render at the new route named its session in the naming generation of the route before.
test("a navigation at default priority from an effect names no session of the route before in any states read", async () => {
  const mover = createElement(NavigateInEffect, { to: "/agents" });
  expect(namingRouteBefore(await readsAfterMove(mover))).toEqual([]);
});

test("a navigation through Navigate with replace names no session of the route before in any states read", async () => {
  const mover = createElement(Navigate, { replace: true, to: "/agents" });
  expect(namingRouteBefore(await readsAfterMove(mover))).toEqual([]);
});

test("a synchronous navigation names no session of the route before in any states read", async () => {
  expect(namingRouteBefore(await readsAfterMove(undefined))).toEqual([]);
});

test("a states read asked for while a navigation holds the page's cut answers every session it names", async () => {
  const mover = createElement(NavigateInEffect, { to: "/agents" });
  let reading: Promise<readonly AgentRow[]> | undefined;
  const atCommit = createElement(ReadStatesAtCommit, {
    answer: (answer) => {
      reading = answer;
    },
  });
  await onMovedPage(
    mover,
    async (reads) => {
      expect(reading).toBeDefined();
      expect(
        (await reading)?.map((row) => row.session_id),
        `states reads: ${JSON.stringify(reads)}`
      ).toContain("s-9");
      expect(reads.some((sessions) => sessions.includes("s-9"))).toBe(true);
    },
    atCommit
  );
});
