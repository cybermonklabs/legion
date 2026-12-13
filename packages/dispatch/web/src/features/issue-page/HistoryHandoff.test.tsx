import { afterEach, beforeEach, describe, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import {
  type IntersectionControl,
  installIntersectionObserver,
} from "../../__tests__/intersection-observer";
import { api } from "../../api/client";
import type { DisplayTree, HandoffBodies, HandoffSummary, IssueDetails } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { StandaloneHistory as IssueHistory } from "./details-drawer-fixture";
import capturedBodies from "./fixtures/handoff-bodies.json";
import { HistoryHandoff, useHandoffFold } from "./HistoryHandoff";
import { useHandoffBodies } from "./handoff-band";
import { handoffBodyKey } from "./handoff-body-loader";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";

/**
 * A handoff's fields in the issue's history (`HistoryHandoff.tsx`, the plan's D11 and D12): a
 * list is one numbered entry for each item, an object each key with its value, each value inside
 * them by the same rule, an empty one None, and only the fold control folds them.
 */

const KEY = "CORE-1";

const LISTED: HandoffSummary = {
  author: { id: "fedcba9876543210", kind: "session", origin: { session_title: "Implementer" } },
  created_at: "2026-11-19T11:30:00Z",
  id: "handoff-1",
  issue_key: KEY,
  phase: "implement",
  version: 2,
};

// The reads a row spies on, each put back after it.
let getHandoff: Mock<typeof api.getHandoff> | undefined;
let summaries: Mock<typeof api.getIssueSummary> | undefined;
let names: Mock<typeof api.getReferenceTargets> | undefined;
beforeEach(() => {
  getHandoff = undefined;
  summaries = undefined;
  names = undefined;
});
afterEach(() => {
  getHandoff?.mockRestore();
  summaries?.mockRestore();
  names?.mockRestore();
});

/** Brings the place of every handoff the history watches within one screen of Details' view, as
 *  the browser's observer reports it, and lets the read that sends land. */
async function showHandoffs(near: IntersectionControl): Promise<void> {
  await act(async () => {
    for (const element of near.observed()) near.show(element);
  });
}

interface DrawnHandoff {
  bodies: Mock<typeof api.getHandoffBodies>;
  fields: HTMLElement;
  near: IntersectionControl;
  unmount: () => void;
}

async function drawBody(body: unknown, trees?: Record<string, DisplayTree>): Promise<DrawnHandoff> {
  return drawText(JSON.stringify(body), trees);
}

async function drawText(text: string, trees?: Record<string, DisplayTree>): Promise<DrawnHandoff> {
  const near = installIntersectionObserver();
  const bodies = spyOn(api, "getHandoffBodies").mockResolvedValue({
    bodies: [
      {
        body: text,
        id: LISTED.id,
        ...(trees === undefined ? {} : { field_trees: trees }),
      },
    ],
    left: [],
  });
  const restore = drawHistoryWithHandoff();
  const unmount = () => {
    restore();
    near.restore();
    bodies.mockRestore();
  };
  try {
    const entry = await handoffEntry();
    await showHandoffs(near);
    const toggle = within(entry).getByRole("button", { name: CONTROL_LABELS.hide_fields });
    const fields = await waitFor(() => {
      const found = document.getElementById(toggle.getAttribute("aria-controls") ?? "");
      if (found?.tagName !== "DL") throw new Error("the handoff's fields are not drawn");
      return found;
    });
    return { bodies, fields, near, unmount };
  } catch (error) {
    unmount();
    throw error;
  }
}

function fieldValue(fields: HTMLElement, key: string): HTMLElement {
  const field = [...fields.querySelectorAll<HTMLElement>("[data-handoff-field]")].find(
    (element) => element.getAttribute("data-handoff-field") === key
  );
  const value = field?.querySelector<HTMLElement>(":scope > dd");
  if (value == null) throw new Error(`the fields draw no ${key}`);
  return value;
}

function memberValue(scope: HTMLElement, key: string): HTMLElement {
  const member = [...scope.querySelectorAll<HTMLElement>("[data-handoff-key]")].find(
    (element) => element.getAttribute("data-handoff-key") === key
  );
  const value = member?.querySelector<HTMLElement>(":scope > dd");
  if (value == null) throw new Error(`no member ${key} is drawn`);
  return value;
}

function items(scope: HTMLElement): string[] {
  const list = scope.querySelector("ol");
  if (list === null) throw new Error("no list is drawn");
  return [...list.querySelectorAll(":scope > li")].map((item) => item.textContent ?? "");
}

function nestedIn(levels: number, inner: unknown): unknown {
  let value = inner;
  for (let level = levels; level >= 1; level -= 1) {
    value = level % 2 === 1 ? [value] : { deeper: value };
  }
  return value;
}

/** How deep `value` nests lists and objects: 0 for anything else, 1 for a list or an object
 *  holding none, and one more for each level inside. Measured by a loop with a stack of its own,
 *  so a value nested past the call stack's size is measured too; a value met twice is read once. */
function nesting(value: unknown): number {
  let deepest = 0;
  const seen = new Set<object>();
  const open: [unknown, number][] = [[value, 1]];
  for (let next = open.pop(); next !== undefined; next = open.pop()) {
    const [part, level] = next;
    if (part === null || typeof part !== "object" || seen.has(part)) continue;
    seen.add(part);
    deepest = Math.max(deepest, level);
    for (const inner of Object.values(part)) open.push([inner, level + 1]);
  }
  return deepest;
}

test("drawn handoff fields share the body's cache observer and keep their elements as it answers", async () => {
  const near = installIntersectionObserver();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(handoffBodyKey(LISTED.id), {
    body: JSON.stringify({ summary: "The first answer." }),
    id: LISTED.id,
  });
  function Fields(): ReactNode {
    const bodies = useHandoffBodies(KEY, true).value;
    return (
      <>
        {["first", "second", "third"].map((key) => (
          <HistoryHandoff
            bodies={bodies}
            folded={false}
            handoffId={LISTED.id}
            key={key}
            onFold={() => {}}
          />
        ))}
      </>
    );
  }
  const view = render(
    <QueryClientProvider client={client}>
      <Fields />
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(view.container.querySelectorAll("dl")).toHaveLength(3));
    expect(
      client
        .getQueryCache()
        .find({ queryKey: handoffBodyKey(LISTED.id) })
        ?.getObserversCount(),
      "each drawn field built its own body observer"
    ).toBe(1);
    const first = view.container.querySelector("dl");
    act(() => {
      client.setQueryData(handoffBodyKey(LISTED.id), {
        body: JSON.stringify({ summary: "The later answer." }),
        id: LISTED.id,
      });
    });
    await waitFor(() => expect(view.container.querySelectorAll("dl")).toHaveLength(3));
    await waitFor(() => expect(first?.textContent).toContain("The later answer."));
    expect(view.container.querySelector("dl")).toBe(first);
  } finally {
    view.unmount();
    client.clear();
    near.restore();
  }
});

describe("a handoff's values are drawn as lists and keys", () => {
  test("H1: a list is one numbered entry for each item", async () => {
    const drawn = await drawBody({
      filesChanged: ["web/src/a.ts", "web/src/b.ts", "web/src/a.ts"],
    });
    try {
      const value = fieldValue(drawn.fields, "filesChanged");
      expect(items(value)).toEqual(["web/src/a.ts", "web/src/b.ts", "web/src/a.ts"]);
      expect(value.querySelector("ol")?.className).toContain("list-decimal");
      expect(value.querySelector("pre"), "the list is drawn as JSON").toBeNull();
      expect(value.textContent).not.toContain("[");
      const box = value.querySelector("ol")?.parentElement;
      expect(box?.className).toContain("max-h-64");
      expect(box?.className).toContain("overflow-auto");
    } finally {
      drawn.unmount();
    }
  });

  test("H2: an object is each key with its value", async () => {
    const drawn = await drawBody({
      implementerProof: { verdict: "verified", how: "Each check was run again, and passed." },
    });
    try {
      const value = fieldValue(drawn.fields, "implementerProof");
      expect(value.querySelector("pre"), "the object is drawn as JSON").toBeNull();
      expect(
        [...value.querySelectorAll("[data-handoff-key] > dt")].map((label) => label.textContent)
      ).toEqual(["Verdict", "How"]);
      expect(memberValue(value, "verdict").textContent).toBe("verified");
      expect(memberValue(value, "how").textContent).toBe("Each check was run again, and passed.");
      expect(value.textContent).not.toContain("{");
    } finally {
      drawn.unmount();
    }
  });

  test("H3: a list of objects, and an object in an object", async () => {
    const drawn = await drawBody({
      keyFindings: [
        { severity: "minor", file: "store/read.go", description: "Run **bun test** again." },
        { severity: "important", file: "store/write.go", description: "A key is missing." },
      ],
      plan: { document: "the plan", version: 6, outcome: { kind: "unchanged" } },
    });
    try {
      const findings = fieldValue(drawn.fields, "keyFindings");
      const entries = [...(findings.querySelector("ol")?.querySelectorAll(":scope > li") ?? [])];
      expect(entries).toHaveLength(2);
      const [first, second] = entries as HTMLElement[];
      if (first === undefined || second === undefined) throw new Error("no finding is drawn");
      expect(memberValue(first, "severity").textContent).toBe("minor");
      expect(memberValue(first, "file").textContent).toBe("store/read.go");
      expect(memberValue(first, "description").textContent).toBe("Run **bun test** again.");
      expect(
        first.querySelector("strong"),
        "a string inside a list is drawn as markdown"
      ).toBeNull();
      expect(memberValue(second, "severity").textContent).toBe("important");

      const plan = fieldValue(drawn.fields, "plan");
      expect(memberValue(plan, "document").textContent).toBe("the plan");
      expect(memberValue(plan, "version").textContent).toBe("6");
      expect(memberValue(memberValue(plan, "outcome"), "kind").textContent).toBe("unchanged");
    } finally {
      drawn.unmount();
    }
  });

  test("H4: an empty list and an empty object read None", async () => {
    const drawn = await drawBody({
      failures: [],
      notes: {},
      review: { findings: [], outcome: {} },
    });
    try {
      expect(fieldValue(drawn.fields, "failures").textContent).toBe(CONTROL_LABELS.none);
      expect(fieldValue(drawn.fields, "notes").textContent).toBe(CONTROL_LABELS.none);
      const review = fieldValue(drawn.fields, "review");
      expect(memberValue(review, "findings").textContent).toBe(CONTROL_LABELS.none);
      expect(memberValue(review, "outcome").textContent).toBe(CONTROL_LABELS.none);
    } finally {
      drawn.unmount();
    }
  });

  // A value nested deeper than the page draws as lists and keys: its first 8 levels are lists and
  // keys, and the value below them is its JSON text, in the box that bounds an entry's open
  // height, so no handoff's nesting sets how deep the page's elements go.
  test("H10: a value nested past 8 levels draws 8 as lists and keys, and the rest as its JSON text in the box", async () => {
    const rest = nestedIn(4, "The bottom of the value.");
    const drawn = await drawBody({ nested: nestedIn(8, rest) });
    try {
      const value = fieldValue(drawn.fields, "nested");
      expect(value.querySelectorAll("[data-handoff-list] > li")).toHaveLength(4);
      const keys = [...value.querySelectorAll<HTMLElement>("[data-handoff-key]")];
      expect(keys.map((key) => key.getAttribute("data-handoff-key"))).toEqual([
        "deeper",
        "deeper",
        "deeper",
        "deeper",
      ]);
      const texts = value.querySelectorAll("pre");
      expect(texts, "the rest is not drawn as one JSON text").toHaveLength(1);
      const text = texts[0];
      expect(text?.textContent).toBe(JSON.stringify(rest));
      expect(keys.at(-1)?.querySelector(":scope > dd > pre")).toBe(text ?? null);
      expect(text?.querySelector("ol, dl, [data-handoff-key]")).toBeNull();
      expect(text?.className).toContain("max-h-64");
      expect(text?.className).toContain("overflow-auto");
      expect(text?.className).toContain("whitespace-pre-wrap");
    } finally {
      drawn.unmount();
    }
  });

  // Any session can record a handoff nested 3,000 deep, about 20 KB of JSON, far under what the
  // server takes. Drawn as lists and keys to the bottom it throws out of React (the call stack's
  // size) for every reader of Details; past 8 levels it is the JSON text in the box.
  test("H11: a value nested 3,000 deep draws, with the levels past 8 as its JSON text in the box", async () => {
    const rest = nestedIn(3_000 - 8, "The bottom of the value.");
    const drawn = await drawBody({ nested: nestedIn(8, rest) });
    try {
      const value = fieldValue(drawn.fields, "nested");
      expect(value.querySelectorAll("[data-handoff-list] > li")).toHaveLength(4);
      expect(value.querySelectorAll("[data-handoff-key]")).toHaveLength(4);
      const text = value.querySelector("pre");
      expect(text?.className).toContain("max-h-64");
      expect(text?.className).toContain("overflow-auto");
      // The text has no indent, so it is no longer than the body it comes from, however deep the
      // value nests: an indent a level would make it millions of characters.
      expect(
        text?.textContent === JSON.stringify(rest),
        "the levels past 8 are not drawn as their JSON text"
      ).toBe(true);
      expect(text?.textContent?.length ?? 0).toBeLessThan(
        JSON.stringify({ nested: nestedIn(8, rest) }).length
      );
    } finally {
      drawn.unmount();
    }
  });

  // The most the server takes: 10,000 levels counting the body's own object, which any session
  // can record on any open issue. `JSON.stringify` recurses once a level, and in Chrome's engine
  // throws the call stack's size from about 4,500 levels, so the page gives it no list or object
  // nested past the 8 levels it draws as lists and keys, neither to read the field's rows nor to
  // write the text past those levels. JavaScriptCore, which runs these rows, does not throw there,
  // so the row reads what each call was given; the browser row of `e2e/issue-page-m.e2e.ts` reads
  // the page in Chrome's engine.
  test("H12: a value nested 9,999 deep, the server's most, draws with no JSON.stringify of a value nested past 8 levels", async () => {
    const depth = 9_999;
    const stringify = spyOn(JSON, "stringify");
    let drawn: DrawnHandoff | undefined;
    try {
      drawn = await drawText(`{"f":${"[".repeat(depth)}1${"]".repeat(depth)}}`);
      const given = stringify.mock.calls.map(([value]) => nesting(value));
      expect(
        Math.max(0, ...given),
        "JSON.stringify was given a value nested past the 8 levels drawn as lists"
      ).toBeLessThanOrEqual(8);
      const value = fieldValue(drawn.fields, "f");
      expect(value.querySelectorAll("[data-handoff-list]")).toHaveLength(8);
      const texts = value.querySelectorAll("pre");
      expect(texts, "the levels past 8 are not drawn as one JSON text").toHaveLength(1);
      const rest = depth - 8;
      expect(texts[0]?.textContent?.length).toBe(2 * rest + 1);
      expect(
        texts[0]?.textContent === `${"[".repeat(rest)}1${"]".repeat(rest)}`,
        "the levels past 8 are not drawn as their JSON text"
      ).toBe(true);
    } finally {
      stringify.mockRestore();
      drawn?.unmount();
    }
  });

  // Each shape the bodies of two real issues held (`fixtures/handoff-bodies.json`): every key at
  // the top is a field, every key of an object inside it is drawn, every item of a list inside it
  // is one entry, and every string inside them is drawn as written.
  test("H5: each shape of the captured bodies draws every key", async () => {
    await warmMarkdownRenderer();
    expect(capturedBodies.length, "the fixture holds the captured shapes").toBeGreaterThan(5);
    // The bodies cite issues by their addresses, which the renderer names by each one's title.
    summaries = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
      documents: [],
      key,
      project: "ACME",
      status: "in_progress",
      title: "An issue",
    }));
    // They cite documents too, which those summaries leave out, so each asks the names read
    // whether a delete marked it, which answers it gone.
    names = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
      targets: refs.map((ref) => ({ gone: true, kind: "artifact", name: "", ref })),
    }));
    for (const captured of capturedBodies) {
      const body: Record<string, unknown> = JSON.parse(captured.body);
      const drawn = await drawBody(body);
      try {
        expect(
          [...drawn.fields.querySelectorAll(":scope > [data-handoff-field]")].map((field) =>
            field.getAttribute("data-handoff-field")
          ),
          `the top-level keys of handoff ${captured.id}`
        ).toEqual(Object.keys(body));
        for (const [key, value] of Object.entries(body)) {
          if (value === null || typeof value !== "object") continue;
          const shown = fieldValue(drawn.fields, key);
          const inner = { keys: [] as string[], items: 0, strings: [] as string[] };
          const walk = (part: unknown): void => {
            if (Array.isArray(part)) {
              inner.items += part.length;
              for (const item of part) walk(item);
            } else if (part !== null && typeof part === "object") {
              for (const [member, held] of Object.entries(part)) {
                inner.keys.push(member);
                walk(held);
              }
            } else if (typeof part === "string") {
              inner.strings.push(part);
            }
          };
          walk(value);
          expect(
            [...shown.querySelectorAll("[data-handoff-key]")].map((member) =>
              member.getAttribute("data-handoff-key")
            ),
            `the keys inside ${key} of handoff ${captured.id}`
          ).toEqual(inner.keys);
          expect(
            shown.querySelectorAll("[data-handoff-list] > li"),
            `the items inside ${key} of handoff ${captured.id}`
          ).toHaveLength(inner.items);
          for (const words of inner.strings) {
            expect(shown.textContent, `a string inside ${key} of handoff ${captured.id}`).toContain(
              words
            );
          }
        }
      } finally {
        drawn.unmount();
      }
    }
  });

  // A string field is drawn from the reading the server sent beside the body in the bodies
  // answer (`field_trees`), not read again on the page: where the two differ, the tree's words
  // are drawn. An entry that carries no trees - the first of an answer, whose trees alone would
  // pass the answer's limit - is read by the renderer itself, from the words as stored.
  test("H8: a string field is drawn from the answer's tree", async () => {
    await warmMarkdownRenderer();
    const tree = displayTree("The **server's** reading of the summary.") as DisplayTree;
    const drawn = await drawBody({ summary: "The words as stored." }, { "/summary": tree });
    try {
      const summary = fieldValue(drawn.fields, "summary");
      await waitFor(() => expect(summary.textContent).toBe("The server's reading of the summary."));
      expect(summary.querySelector("strong")?.textContent).toBe("server's");
    } finally {
      drawn.unmount();
    }

    const untreed = await drawBody({ summary: "The **stored** words, read on the page." });
    try {
      const summary = fieldValue(untreed.fields, "summary");
      await waitFor(() => expect(summary.textContent).toBe("The stored words, read on the page."));
      expect(summary.querySelector("strong")?.textContent).toBe("stored");
    } finally {
      untreed.unmount();
    }
  });

  test("H9: the fold control folds and opens, and is the only thing that folds", async () => {
    const drawn = await drawBody({
      summary: "First pass",
      filesChanged: ["web/src/a.ts"],
      implementerProof: { verdict: "verified" },
    });
    try {
      const toggle = screen.getByRole("button", { name: CONTROL_LABELS.hide_fields });
      for (const pressed of [
        drawn.fields,
        fieldValue(drawn.fields, "filesChanged"),
        fieldValue(drawn.fields, "implementerProof"),
        fieldValue(drawn.fields, "summary"),
      ]) {
        await userEvent.click(pressed);
        expect(toggle, "a press off the fold control folded the handoff").toHaveAttribute(
          "aria-expanded",
          "true"
        );
      }

      await userEvent.click(toggle);
      expect(toggle).toHaveAttribute("aria-expanded", "false");
      expect(toggle).toHaveTextContent(CONTROL_LABELS.show_fields);
      expect(document.querySelector("[data-handoff-field]")).toBeNull();

      act(() => toggle.focus());
      await userEvent.keyboard("{Enter}");
      expect(toggle).toHaveAttribute("aria-expanded", "true");
      expect(toggle).toHaveTextContent(CONTROL_LABELS.hide_fields);
      await screen.findByText("web/src/a.ts");
      await showHandoffs(drawn.near);
      expect(drawn.bodies, "opening the handoff again read its body again").toHaveBeenCalledTimes(
        1
      );
    } finally {
      drawn.unmount();
    }
  });
});

function HistoryWithHandoff(): ReactNode {
  return (
    <IssueHistory
      activityFollowing={undefined}
      addressed={undefined}
      fold={useHandoffFold(KEY)}
      issue={{ artifacts: [], key: KEY } as unknown as IssueDetails}
      item={undefined}
      open
      state={{ [KEY]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 } }}
      visitMark={0}
    />
  );
}

/** Draws `HistoryWithHandoff`, every read but the bodies' answered, and returns what restores
 *  the reads and unmounts it. */
function drawHistoryWithHandoff(
  handoffs: HandoffSummary[] = [LISTED],
  box?: HTMLElement
): () => void {
  const reads = [
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listSteps").mockResolvedValue({ issue: KEY, tasks: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue(handoffs),
  ];
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["agents"], []);
  const { unmount } = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <HistoryWithHandoff />
      </QueryClientProvider>
    </MemoryRouter>,
    box === undefined ? undefined : { container: box }
  );
  return () => {
    unmount();
    queryClient.clear();
    for (const read of reads) read.mockRestore();
  };
}

async function handoffEntry(id = LISTED.id): Promise<HTMLElement> {
  return waitFor(() => {
    const found = document.querySelector<HTMLElement>(`[data-history-entry="handoff:${id}"]`);
    if (found === null) throw new Error("the history draws no entry of the handoff");
    return found;
  });
}

test("H6: an entry whose body is not read draws the phase, the version, the author, the time and the loading word", async () => {
  const near = installIntersectionObserver();
  const bodies = spyOn(api, "getHandoffBodies").mockImplementation(() => new Promise(() => {}));
  getHandoff = spyOn(api, "getHandoff").mockImplementation(() => new Promise(() => {}));
  const restore = drawHistoryWithHandoff();
  try {
    const entry = await handoffEntry();
    await showHandoffs(near);
    expect(entry.textContent).toContain("recorded the implement handoff, version 2");
    expect(within(entry).getByText("Implementer")).toBeDefined();
    expect(entry.querySelector(`time[datetime="${LISTED.created_at}"]`)).not.toBeNull();
    await waitFor(() =>
      expect(within(entry).getByText(ANSWER_LINES.loading_handoff)).toBeDefined()
    );
    expect(
      getHandoff,
      "the entry read its body by a read of the handoff alone"
    ).not.toHaveBeenCalled();
    expect(bodies).toHaveBeenCalledWith(KEY, [LISTED.id]);
  } finally {
    restore();
    near.restore();
    bodies.mockRestore();
  }
});

test("H7: a failed read draws the failure line with Retry, and the phase, version, author and time stay", async () => {
  const near = installIntersectionObserver();
  const bodies = spyOn(api, "getHandoffBodies").mockRejectedValue(new Error("the bodies are down"));
  getHandoff = spyOn(api, "getHandoff").mockRejectedValue(new Error("the handoff is down"));
  const restore = drawHistoryWithHandoff();
  try {
    const entry = await handoffEntry();
    await showHandoffs(near);
    await waitFor(() =>
      expect(within(entry).getByRole("alert").textContent).toBe(ANSWER_LINES.handoff_unreadable)
    );
    expect(entry.textContent).toContain("recorded the implement handoff, version 2");
    expect(within(entry).getByText("Implementer")).toBeDefined();
    expect(entry.querySelector(`time[datetime="${LISTED.created_at}"]`)).not.toBeNull();
    expect(
      getHandoff,
      "the entry read its body by a read of the handoff alone"
    ).not.toHaveBeenCalled();
    const sent = bodies.mock.calls.length;
    await userEvent.click(within(entry).getByRole("button", { name: CONTROL_LABELS.retry }));
    await waitFor(() => expect(bodies.mock.calls.length).toBe(sent + 1));
    expect(bodies.mock.calls.at(-1)).toEqual([KEY, [LISTED.id]]);
  } finally {
    restore();
    near.restore();
    bodies.mockRestore();
  }
});

test("layout eligibility sends the waiting ids together, preserves a non-square root's observer band, and retains edge-touching and unmeasurable entries", async () => {
  await onFakeClock(async () => {
    const near = installIntersectionObserver();
    const first = Promise.withResolvers<HandoffBodies>();
    const second = Promise.withResolvers<HandoffBodies>();
    const bodies = spyOn(api, "getHandoffBodies")
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise)
      .mockImplementation(() => new Promise(() => {}));
    const listed = Array.from({ length: 7 }, (_, index) => ({
      ...LISTED,
      created_at: `2026-11-19T11:30:0${7 - index}Z`,
      id: `h${index + 1}`,
    }));
    const box = document.createElement("div");
    box.style.overflowY = "auto";
    document.body.append(box);
    // A wide root's observer margin is resolved against its width, not its height. h6 is
    // therefore still in the observer's band even beyond the one-screen request filter.
    const rootRect = spyOn(box, "getBoundingClientRect").mockReturnValue(
      new DOMRect(0, 100, 1_200, 400)
    );
    const deferred = { height: 100, top: 1_200, width: 100 };
    const layout = [
      { height: 100, top: 100, width: 100 },
      { height: 100, top: 600, width: 100 },
      { height: 100, top: 900, width: 100 },
      { height: 100, top: -400, width: 100 },
      { height: 0, top: 0, width: 0 },
      deferred,
      { height: 100, top: 600, width: 100 },
    ];
    const measures: (() => void)[] = [];
    let restore: (() => void) | undefined;
    try {
      restore = drawHistoryWithHandoff(listed, box);
      await handoffEntry("h7");
      const places = listed.map(({ id }, index) => {
        const entry = box.querySelector<HTMLElement>(`[data-history-entry="handoff:${id}"]`);
        if (entry === null) throw new Error(`the history draws no entry of ${id}`);
        const place = within(entry).getByRole("button", {
          name: CONTROL_LABELS.hide_fields,
        }).parentElement;
        const position = layout[index];
        if (place === null || position === undefined) throw new Error(`no place for ${id}`);
        expect(near.observed(), `the band does not watch ${id}`).toContain(place);
        const rect = spyOn(place, "getBoundingClientRect").mockImplementation(
          () => new DOMRect(0, position.top, position.width, position.height)
        );
        measures.push(() => rect.mockRestore());
        return place;
      });
      await act(async () => {
        for (const [index, place] of places.entries()) {
          if (index < 6) near.show(place);
          else near.hide(place);
        }
        await settle();
      });
      expect(bodies.mock.calls).toEqual([[KEY, ["h1", "h2", "h3", "h4", "h5", "h6"]]]);
      const body = JSON.stringify({ filesChanged: [] });
      await act(async () => {
        first.resolve({
          bodies: [{ body, id: "h1" }],
          left: ["h2", "h3", "h4", "h5", "h6"],
        });
        await settle();
      });
      await tick(0);
      expect(
        box.querySelector('[data-history-entry="handoff:h1"] [data-handoff-field]')
      ).not.toBeNull();
      await tick(1_900);
      expect(
        bodies,
        "waiting ids were requested before the drawn answer's 2 s wait"
      ).toHaveBeenCalledTimes(1);
      await tick(200);
      // h7 measures near, but the observer has not admitted it. Layout must not add it and
      // dispatch its own request ahead of h2-h5; both edge contacts and the 0x0 entry remain.
      expect(bodies.mock.calls).toEqual([
        [KEY, ["h1", "h2", "h3", "h4", "h5", "h6"]],
        [KEY, ["h2", "h3", "h4", "h5"]],
      ]);
      await act(async () => {
        second.resolve({
          bodies: ["h2", "h3", "h4", "h5"].map((id) => ({ body, id })),
          left: [],
        });
        await settle();
      });
      await tick(2_100);
      expect(bodies, "the layout-disqualified h6 was requested while far").toHaveBeenCalledTimes(2);

      // No observer report accompanies this layout change. The earlier exclusion must not
      // delete h6's waiting work or membership, or this wheel cannot request it.
      deferred.top = 600;
      await act(async () => {
        box.dispatchEvent(new Event("wheel"));
        await settle();
      });
      expect(bodies.mock.calls).toEqual([
        [KEY, ["h1", "h2", "h3", "h4", "h5", "h6"]],
        [KEY, ["h2", "h3", "h4", "h5"]],
        [KEY, ["h6"]],
      ]);
    } finally {
      restore?.();
      for (const restoreMeasure of measures) restoreMeasure();
      rootRect.mockRestore();
      near.restore();
      bodies.mockRestore();
      box.remove();
    }
  });
});
