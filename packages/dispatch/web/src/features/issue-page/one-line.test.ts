import { expect, test } from "bun:test";
import type { Actor, Agent } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQueryClient } from "@tanstack/react-query";
import { act, renderHook, screen } from "@testing-library/react";
import {
  createElement,
  createRef,
  Fragment,
  type ReactNode,
  type Ref,
  type RefObject,
  StrictMode,
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useState,
} from "react";
import { Route, Routes, useLocation, useNavigate } from "react-router-dom";
import { tick } from "../../__tests__/fake-clock";
import { page, session } from "../../__tests__/registry-page";
import { seedChunk } from "../../__tests__/registry-states";
import { type AgentText, useAgentText } from "../refs/AgentName";
import {
  AGENT_REGISTRY_POLL_MS,
  type AgentRow,
  DraftNaming,
  namesValues,
} from "../refs/agent-registry";
import { agentsQuery } from "../refs/agent-registry-data";
import { readAgentStates, registryOf } from "../refs/agent-registry-store";
import { POST_MARK_WORDS, type PostDeletion } from "../refs/post-marks";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { drawnLine, firstLineOf } from "./first-line";
import { type LineNames, oneLineCut, referenceStandIns, useIssueNames } from "./one-line";
import { NODE_TYPE_NAMES, PRESET_NAMES } from "./page-words";
import { lineNamesOf, Publisher, publishedNames } from "./projection-fixture";

const widthOf = (text: string) => text.length * 7;

function alone(text: string, room: number) {
  return oneLineCut({ after: 0, before: 0, room, text, widthOf });
}

const published = (named?: Parameters<typeof lineNamesOf>[1]) => lineNamesOf("KEY-1", named);

test("a one-line row cuts its first line at a word to the pixels it has, never inside one", () => {
  expect(alone("Short enough.", 200)).toEqual({
    cut: false,
    line: "Short enough.",
    sentence: true,
    under: false,
    wraps: false,
  });

  expect(alone("One sentence. And another.", 200)).toEqual({
    cut: true,
    line: "One sentence.",
    sentence: true,
    under: false,
    wraps: false,
  });

  expect(alone("One sentence. And another.", 13 * 7 + 1).line).toBe("One sentence.");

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

  expect(alone(long, 8 * 7 + 1).line).toBe("The");
  expect(alone(long, 9 * 7 + 1).line).toBe("The page");

  expect(alone("", 100)).toEqual({
    cut: false,
    line: "",
    sentence: false,
    under: false,
    wraps: false,
  });
});

test("a one-line row's first line goes under its other words where they leave it no word", () => {
  const long = "Does the fold open to the frontier on a phone too?";
  expect(oneLineCut({ after: 60, before: 200, room: 300, text: long, widthOf })).toEqual({
    cut: true,
    line: "Does",
    sentence: false,
    under: false,
    wraps: false,
  });
  expect(oneLineCut({ after: 60, before: 230, room: 300, text: long, widthOf })).toEqual({
    cut: true,
    line: "Does the fold open to the",
    sentence: false,
    under: true,
    wraps: false,
  });
  expect(oneLineCut({ after: 0, before: 400, room: 400, text: long, widthOf })).toEqual({
    cut: false,
    line: long,
    sentence: true,
    under: true,
    wraps: false,
  });
});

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

test("a reference the page published no name for reads as written, never as its short form", () => {
  const gone = "dispatch://OTHER-1/comment/0f8e2c3a-6b1d-4e5f-9a7c-2d3e4f5a6b7c";
  const references = referenceStandIns(published());
  const line = references.named(
    drawnLine(firstLineOf(references.standIn(`It follows ${gone} closely. Then more.`)))
  );
  expect(line).toBe(`It follows ${gone} closely.`);
  expect(line).not.toContain("OTHER-1 comment");
});

test("a bare key the page named an issue for reads as its key alone", () => {
  const references = referenceStandIns(
    published({ names: new Map([["dispatch://KEY-7", "The new issue page"]]) })
  );
  expect(references.named(references.standIn("Ask KEY-7 first, not KEY-9."))).toBe(
    "Ask KEY-7 first, not KEY-9."
  );
});

test("a plain line names a block as its chip names it", () => {
  const block = "dispatch://KEY-1/spec#b-r3";
  const references = referenceStandIns(
    published({ lines: new Map([[block, "Every address in a node's words is drawn by its name"]]) })
  );
  expect(references.named(references.standIn(`Keep ${block} as it is.`))).toBe(
    "Keep Every address in a node's words… as it is."
  );
});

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

  expect(lineOf(`Keep ${block} and dispatch://KEY-2 whole. Then more.`)).toBe(
    "Keep R2. Every address and KEY-2 whole."
  );
  const before = `${"word ".repeat(14)}as `;
  expect(lineOf(`${before}${block} says. Then more.`)).toBe(`${before}R2. Every address says.`);
  const long = `${"word ".repeat(17)}as`;
  expect(lineOf(`${long} ${block} says, and more words follow.`)).toBe(`${long} R2. Every…`);

  const references = referenceStandIns(names);
  const first = references.standIn(`See ${block}.`);
  const second = references.standIn("Ask dispatch://KEY-3 first.");
  expect(references.named(`${first} ${second}`)).toBe("See R2. Every address. Ask KEY-3 first.");
});

test("a private-use character the author wrote is drawn as written, never as a reference's name", () => {
  const references = referenceStandIns(
    published({ names: new Map([["dispatch://KEY-2", "Two"]]) })
  );
  const text = "\ue000 marks dispatch://KEY-2 here, and \ue001 is the next icon.";
  expect(references.named(references.standIn(text))).toBe(
    "\ue000 marks KEY-2 here, and \ue001 is the next icon."
  );
});

test("a line cut right after a name that ends with an ellipsis draws one ellipsis", () => {
  const block = "dispatch://KEY-1/spec#b-r2";
  const references = referenceStandIns(
    published({ lines: new Map([[block, "R2. Every address…"]]) })
  );
  const before = `${"word ".repeat(15)}as `;
  const text = `${before}${block} says the rest of it, and more words follow on.`;
  const line = references.named(drawnLine(firstLineOf(references.standIn(text))));
  expect(line.startsWith(`${before}R2. Every address`), `the line is ${line}`).toBe(true);
  expect(line, "the line draws two ellipses").not.toContain("……");
});

test("a line cut right after a name that ends with a full stop still draws its ellipsis", () => {
  const block = "dispatch://KEY-1/spec#b-r2";
  const references = referenceStandIns(
    published({ lines: new Map([[block, "R2. Every address."]]) })
  );
  const before = `${"word ".repeat(15)}as `;
  const text = `${before}${block} says the rest of it, and more words follow on.`;
  expect(references.named(drawnLine(firstLineOf(references.standIn(text))))).toBe(
    `${before}R2. Every address.…`
  );
});

test("a run that ends with the author's own ellipsis is measured with that one alone", () => {
  expect(alone("Hold on, wait… then the rest of the line runs on and on.", 100)).toEqual({
    cut: true,
    line: "Hold on, wait…",
    sentence: false,
    under: false,
    wraps: false,
  });
});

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

function line(lineNames: LineNames, reference: string): string {
  const references = referenceStandIns(lineNames);
  return references.named(references.standIn(`See ${reference}.`));
}

// If this test fails because it is brittle, delete it.
test("a plain line's names are kept while a registry poll names the deleted posts' actors alike", () => {
  const writer = "writer-session";
  const helper = "helper-session";
  const comment = "dispatch://KEY-1/comment/c-deleted";
  const by: Actor = { id: writer, kind: "session" };
  const deleted = new Map<string, PostDeletion>([[comment, { at: "2026-11-05T10:00:00Z", by }]]);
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
    act(() => {
      poll([listed(writer, "Planner", 1), listed(helper, "Helper", 2)]);
    });
    expect(names.result.current).toBe(first);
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

test("a plain line's names are kept while the full list's poll changes only a session the line does not name, and follow a rename of one it names", () => {
  const writer = "writer-session";
  const helper = "helper-session";
  const other = "other-session";
  const comment = "dispatch://KEY-1/comment/c-deleted";
  const by: Actor = { id: writer, kind: "session" };
  const deleted = new Map<string, PostDeletion>([[comment, { at: "2026-11-05T10:00:00Z", by }]]);
  const cited = new Map([[comment, { author: { id: helper, kind: "session" } }]]);
  const published = publishedNames(new Map([[comment, ""]]), { cited, deleted });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const full = registryOf(client).page.count("full");
  const poll = (agents: readonly Agent[]) =>
    client.setQueryData(agentsQuery().queryKey, [...agents]);
  poll([listed(writer, "Planner", 1), listed(helper, "Helper", 1), listed(other, "Other", 1)]);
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
    act(() => {
      poll([
        listed(writer, "Planner", 1),
        listed(helper, "Helper", 1),
        listed(other, "Renamed", 2),
      ]);
    });
    expect(names.result.current, "a rename of a session the line does not name").toBe(first);
    act(() => {
      poll([
        listed(writer, "Planner", 1),
        listed(helper, "Builder", 2),
        listed(other, "Renamed", 2),
      ]);
    });
    expect(names.result.current, "a rename of the cited post's author").not.toBe(first);
    expect(line(names.result.current, comment)).toBe(
      `See KEY-1 · comment by Builder · ${POST_MARK_WORDS.deleted_by} Planner.`
    );
  } finally {
    names.unmount();
    full();
  }
});

test("a plain line draws a name the page still reads as its kind, and one it read as none as written", () => {
  const block = "dispatch://KEY-1/spec#b-r1";
  const issue = "dispatch://KEY-9";
  const linesOf = (answered: Parameters<typeof publishedNames>[1]) => {
    const names = renderHook(() => useIssueNames("KEY-1"), {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(
          QueryClientProvider,
          { client: new QueryClient() },
          createElement(
            ReferenceNamesProvider,
            null,
            createElement(Publisher, { published: publishedNames(new Map(), answered) }),
            children
          )
        ),
    });
    try {
      return [block, issue].map((reference) => line(names.result.current, reference));
    } finally {
      names.unmount();
    }
  };
  expect(linesOf({ asked: [block, issue] })).toEqual([`See ${PRESET_NAMES.spec}.`, "See KEY-9."]);
  expect(linesOf({ gone: new Set([block]), unnamed: new Set([issue]) })).toEqual([
    `See ${block}.`,
    `See ${issue}.`,
  ]);
});

const CITED = "dispatch://CORE-1/comment/c-1";

function citedBy(author: string) {
  return publishedNames(new Map([[CITED, ""]]), {
    cited: new Map([[CITED, { author: { id: author, kind: "session" } }]]),
  });
}

const CITED_BY = { "s-1": citedBy("s-1"), "s-3": citedBy("s-3") };

function citedPage(author: keyof typeof CITED_BY, ...children: ReactNode[]): ReactNode {
  return createElement(
    ReferenceNamesProvider,
    null,
    createElement(Publisher, { published: CITED_BY[author] }),
    ...children
  );
}

type Folds = Map<string, (folded: boolean) => void>;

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

function IssueLine({ folds }: { readonly folds: Folds }): ReactNode {
  const lineNames = useIssueNames("CORE-1");
  const draw = useMemo(() => () => line(lineNames, CITED), [lineNames]);
  return createElement(KeptLine, { draw, folds, testId: "issue" });
}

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

interface StageControl {
  set: (scene: Scene) => void;
}

function Stage({
  folds,
  ref,
}: {
  readonly folds: Folds;
  readonly ref: Ref<StageControl>;
}): ReactNode {
  const [{ author, draft, issue }, setScene] = useState(NOTHING_DRAWN);
  useImperativeHandle(ref, () => ({ set: setScene }), []);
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

type Step =
  | `${"fold" | "mount" | "source" | "unfold" | "unmount"} ${"draft" | "issue"}`
  | `to ${"/agents" | "/issues/CORE-1" | "/issues/CORE-1/asks/a-1"}`;

interface Lifetime {
  drafted: Set<string>;
  readonly folded: { draft: boolean; issue: boolean };
  kept: Set<string>;
  route: string;
  scene: Scene;
}

const onIssuePage = (route: string) =>
  route === "/issues/CORE-1" || route.startsWith("/issues/CORE-1/");

function drawnOf({ folded, route, scene }: Lifetime): {
  readonly draft: string | undefined;
  readonly issue: string | undefined;
} {
  return {
    draft: scene.draft.mounted && !folded.draft ? scene.draft.cites : undefined,
    issue: scene.issue && onIssuePage(route) && !folded.issue ? scene.author : undefined,
  };
}

async function take(
  step: Step,
  life: Lifetime,
  {
    control,
    folds,
    navigate,
  }: {
    readonly control: RefObject<StageControl | null>;
    readonly folds: Folds;
    readonly navigate: (to: string) => Promise<void>;
  }
): Promise<void> {
  const { scene } = life;
  const show = async (next: Scene) => {
    life.scene = next;
    await act(async () => {
      control.current?.set(next);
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
    case "to /agents":
    case "to /issues/CORE-1":
    case "to /issues/CORE-1/asks/a-1":
      life.route = step.slice("to ".length);
      if (!onIssuePage(life.route)) life.folded.issue = false;
      await navigate(life.route);
  }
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

// If this test fails because it is brittle, delete it.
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
    const control = createRef<StageControl>();
    const folds: Folds = new Map();
    const life: Lifetime = {
      drafted: new Set(),
      folded: { draft: false, issue: false },
      kept: new Set(),
      route: "/issues/CORE-1",
      scene: NOTHING_DRAWN,
    };
    try {
      const stage = createElement(Stage, { folds, ref: control });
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

function RoutedLine({ text }: { readonly text: AgentText }): ReactNode {
  const { pathname } = useLocation();
  const drawn = pathname === "/agents" ? "s-3" : "s-1";
  return createElement("p", { "data-testid": "routed" }, text.sessionText(drawn, undefined));
}

function RoutedHost(): ReactNode {
  const text = useAgentText("routed line");
  return createElement(RoutedLine, { text });
}

function NavigateInEffect({ to }: { readonly to: string }): ReactNode {
  const navigate = useNavigate();
  useEffect(() => {
    navigate(to);
  }, [navigate, to]);
  return null;
}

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

test("a states read asked for while a navigation holds the page's cut answers every session it names", async () => {
  const view = page(() => [session("s-1"), session("s-3"), session("s-9")]);
  const asked: { reading?: Promise<readonly AgentRow[]> } = {};
  const host = createElement(RoutedHost);
  const atCommit = createElement(ReadStatesAtCommit, {
    answer: (reading) => {
      asked.reading = reading;
    },
  });
  const mover = createElement(
    Routes,
    null,
    createElement(Route, {
      element: createElement(NavigateInEffect, { to: "/agents" }),
      path: "/issues/CORE-1",
    }),
    createElement(Route, { element: null, path: "*" })
  );
  try {
    await view.show(createElement(Fragment, null, host, atCommit));
    expect(screen.getByTestId("routed").textContent).toBe("Title of s-1");
    const before = view.reads.length;
    await view.show(createElement(Fragment, null, host, atCommit, mover));
    expect(asked.reading).toBeDefined();
    const answered = (await asked.reading)?.map((row) => row.session_id);
    const reads = view.reads.slice(before).map(({ sessions }) => sessions);
    expect(answered, `states reads: ${JSON.stringify(reads)}`).toContain("s-9");
    expect(reads.some((sessions) => sessions.includes("s-9"))).toBe(true);
  } finally {
    view.end();
  }
});
