import { beforeAll, expect, spyOn, test } from "bun:test";
import type { AskRead, AskThreadRow, MessageRead } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import type { ComponentProps } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import type { PublishedReferences } from "../../refs/reference-names";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { NoTooltips } from "../NoTooltips";
import type { OneLineBox } from "../one-line";
import { Publisher, publishedNames } from "../projection-fixture";
import { AppProviders } from "../slots/stage-fixtures";
import agentsBody from "./fixtures/agents-registry.json";
import approvalBody from "./fixtures/asks-approval.json";
import decisionsBody from "./fixtures/asks-decision-block.json";
import changedBody from "./fixtures/comments-orphaned-changed.json";
import deletedBody from "./fixtures/comments-orphaned-deleted.json";
import noteBody from "./fixtures/messages-note.json";
import { ThreadRow } from "./ThreadRow";
import { orphanedRow, fixtureRecord as record } from "./thread-fixtures";
import { type ThreadRecord, threadRecords } from "./thread-records";
import { threadRow } from "./thread-row";

const KEY = "ACME-12";
const WIDTH = 7;
const widthOf: OneLineBox["widthOf"] = (text, size) => text.length * WIDTH * (size / 0.875);

type Options = Partial<Omit<ComponentProps<typeof ThreadRow>, "record">> & {
  readonly published?: PublishedReferences;
  readonly width?: number;
};

/** The row's real providers and captured registry; only the font's measured width is supplied.
 *  `redraw` draws the same row again inside the same mounted providers, with other options. */
function drawRow(shown: ThreadRecord, options: Options = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["agents"], agentsBody);
  const tree = ({ published, width = 904, ...props }: Options) => (
    <MemoryRouter>
      <AppProviders client={client}>
        {published === undefined ? null : <Publisher published={published} />}
        <NoTooltips>
          <ol>
            <ThreadRow
              box={{ family: "test", rem: 16, width, widthOf }}
              href={`/issues/${KEY}/threads/${shown.id}?choice=all`}
              issueKey={KEY}
              mark={undefined}
              {...props}
              record={shown}
            />
          </ol>
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  const view = render(tree(options));
  return { ...view, client, redraw: (next: Options) => view.rerender(tree(next)) };
}

/** Alter text, not an API shape: the record still comes from the captured comment page. */
function commentWith(body: string): ThreadRecord {
  const base = record("b5979723");
  if (base.kind !== "comment") throw new Error("The fixture is not a comment.");
  return { ...base, root: { ...base.root, body, body_tree: undefined } };
}

/** The row's first line once it is drawn with text. A row that draws no first line yet, or an
 *  empty one, keeps the wait going. */
function readLine(view: { container: HTMLElement }): Promise<HTMLElement> {
  return waitFor(() => {
    const line = view.container.querySelector<HTMLElement>("[data-thread-first-line]");
    if (line === null) throw new Error("The row draws no first line.");
    expect(line.textContent ?? "").not.toBe("");
    return line;
  });
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test("ROW-6: the root's whole first line includes its second sentence, but not its next line", async () => {
  const view = drawRow(
    commentWith("Read **the first sentence**. Read the second too.\nDo not draw the next line.")
  );
  const line = await readLine(view);
  expect(line.textContent).toBe("Read the first sentence. Read the second too.");
  expect(line.title).toBe("Read the first sentence. Read the second too.");
});

test("ROW-6: the production note's Markdown is projected, not drawn as source", async () => {
  const shown = threadRecords(noteBody as MessageRead)[0];
  if (shown === undefined) throw new Error("No note fixture.");
  const view = drawRow(shown);
  expect((await readLine(view)).textContent).toBe("Fly meeting grid on test");
  expect(view.container.querySelector("[data-thread-kind]")?.textContent).toBe("Note");
});

test("ROW-6, U5: a narrow first line is cut at a short word and its title keeps every word", async () => {
  const whole = "The row needs a code-owner to read the next change. ".repeat(12).trim();
  const view = drawRow(commentWith(whole), { width: 358 });
  const line = await readLine(view);
  const shown = line.textContent ?? "";
  expect(shown.endsWith("…")).toBe(true);
  expect(whole.startsWith(shown.slice(0, -1))).toBe(true);
  expect(whole[shown.length - 1]).toBe(" ");
  expect(line.title).toBe(whole);
  expect(shown).not.toContain("c…");
});

test("U5: a 16+ character unbroken word can end inside, with the whole word in the title", async () => {
  const whole = `Read ${"long-file-name-".repeat(30)} next`;
  const view = drawRow(commentWith(whole), { width: 358 });
  const line = await readLine(view);
  const shown = line.textContent ?? "";
  expect(shown.length).toBeGreaterThan(20);
  expect(shown.endsWith("…")).toBe(true);
  expect(whole.startsWith(shown.slice(0, -1))).toBe(true);
  expect(whole[shown.length - 1]).not.toBe(" ");
  expect(line.title).toBe(whole);
});

test("ROW-6: resizing the list recomputes the two-line cut, and an uncut line has no added ellipsis", async () => {
  const whole =
    "The row has more than one hundred characters, but a wide list must keep the whole first line without a fixed character cap.";
  const view = drawRow(commentWith(whole), { width: 358 });
  const line = await readLine(view);
  const row = view.container.querySelector("[data-thread-row]");
  expect(row).not.toBeNull();
  const cut = line.textContent ?? "";
  expect(cut.endsWith("…")).toBe(true);
  expect(whole.startsWith(cut.slice(0, -1))).toBe(true);
  view.redraw({ width: 1800 });
  await waitFor(() => expect(line.textContent).toBe(whole));
  expect(view.container.querySelector("[data-thread-row]")).toBe(row);
  expect(await readLine(view)).toBe(line);
  expect(line.title).toBe(whole);
});

test("U9: issue keys and addresses keep the status and possessive, not the issue title; spec and ask keep their names", async () => {
  const issue = "dispatch://ACME-7";
  const spec = `${issue}/spec`;
  const ask = `${issue}/ask/ask-1`;
  const published = {
    ...publishedNames(
      new Map([
        [issue, "The title that belongs only in the record"],
        [spec, "ACME-7 · spec"],
        [ask, "ACME-7 · question"],
      ])
    ),
    statuses: new Map([
      [issue, "in_progress"],
      [spec, "in_progress"],
      [ask, "in_progress"],
    ]),
  };
  const view = drawRow(commentWith(`Read ACME-7's plan and ${issue}, ${spec} and ${ask}.`), {
    published,
    width: 1800,
  });
  const line = await readLine(view);
  await waitFor(() => expect(line.querySelectorAll("[data-status-glyph]")).toHaveLength(4));
  const text = line.textContent?.replaceAll("\u00a0", " ") ?? "";
  expect(text).toContain("ACME-7's");
  expect(text).toContain("ACME-7 · spec");
  expect(text).toContain("ACME-7 · question");
  expect(text).not.toContain("The title");
  expect(text).not.toContain("dispatch://");
  expect(line.querySelector("a")).toBeNull();
});

test("U9: a pull request is its state mark and repository key alone", async () => {
  const read = spyOn(api, "githubRest").mockResolvedValue(
    new Response(
      JSON.stringify({ merged: true, state: "closed", title: "Keep this title in the record" })
    )
  );
  try {
    const view = drawRow(commentWith("Read https://github.com/example-org/repo/pull/12 next."));
    const line = await readLine(view);
    await waitFor(() => expect(line.querySelector('[data-status-glyph="✓"]')).not.toBeNull());
    expect(line.textContent?.replaceAll("\u00a0", " ")).toBe("Read  example-org/repo#12 next.");
    expect(line.textContent).not.toContain("Keep this title");
  } finally {
    read.mockRestore();
  }
});

test("ROW-1 to ROW-3: approval and decision fixtures draw kind and state, but no settled urgency", () => {
  for (const [source, kind, state] of [
    [approvalBody as AskRead, "Approval request", "Changes requested"],
    [decisionsBody[0] as AskThreadRow, "Decision", "Answered"],
  ] as const) {
    const shown = threadRecords(source)[0];
    if (shown === undefined) throw new Error("No captured ask.");
    const view = drawRow(shown);
    expect(view.container.querySelector("[data-thread-kind]")?.textContent).toBe(kind);
    expect(view.container.querySelector("[data-thread-state]")?.textContent).toBe(state);
    expect(view.container.querySelector("[data-thread-kind-mark]")).not.toBeNull();
    expect(view.container.querySelector("[data-thread-urgency]")).toBeNull();
    view.unmount();
  }
});

test("ROW-2 and ROW-3: the known reader's open ask shows its turn and a phone's named flag", () => {
  const shown = record("4b7efdcf");
  const view = drawRow(shown, { reader: shown.waitsOn, width: 358 });
  expect(view.container.querySelector("[data-thread-state]")?.textContent).toBe("Waiting on you");
  const urgency = view.container.querySelector("[data-thread-urgency]");
  expect(urgency?.querySelector("svg")).not.toBeNull();
  expect(urgency?.getAttribute("title")).toMatch(/^(Blocking|High|Medium|Low)$/);
  view.unmount();
  const unknown = drawRow(shown, { width: 632 });
  expect(unknown.container.querySelector("[data-thread-state]")?.textContent).toBe("Open");
  expect(unknown.container.querySelector("[data-thread-urgency]")?.textContent).toMatch(
    /^(Blocking|High|Medium|Low)$/
  );
});

test("ROW-4 and ROW-5: a short age has one time, its long title and a neighbouring unread mark", () => {
  const shown = record("18ddeb81");
  const view = drawRow(shown, { mark: "3+" });
  const time = view.container.querySelector("[data-thread-activity] time");
  expect(view.container.querySelectorAll("time")).toHaveLength(1);
  expect(time?.getAttribute("datetime")).toBe(shown.lastActivity);
  expect(time?.textContent).toMatch(/^\d+[mhd]$/);
  expect(time?.getAttribute("title")).toBeTruthy();
  expect(view.container.querySelector("time time")).toBeNull();
  expect(view.container.querySelector("[data-thread-mark]")?.textContent).toBe("3+");
  expect(view.container.querySelector("[data-thread-first-line]")?.className).toContain(
    "font-medium"
  );
});

test("ROW-4: the age column switches at the list's 1280 px width, not the window's width", () => {
  const narrow = drawRow(record("18ddeb81"), { width: 1279 });
  expect(narrow.container.querySelector(".w-56")).toBeNull();
  narrow.unmount();
  const wide = drawRow(record("18ddeb81"), { width: 1280 });
  expect(wide.container.querySelector(".w-56")).not.toBeNull();
});

test("ROW-5: the mark stands right after the age, at the start of a box at least 32 px wide, at 358 px, 1279 px and 1280 px", () => {
  for (const width of [358, 1279, 1280]) {
    const view = drawRow(record("18ddeb81"), { mark: "25", width });
    const age = view.container.querySelector("[data-thread-activity]");
    const box = view.container.querySelector("[data-thread-mark]")?.parentElement;
    // The box follows the age at once, its mark at its start, so the 8 px gap of the line stands
    // between the age and the mark whatever the mark's width; set at the box's end, "25" stood
    // 15 px from its age at 390 px (the design row of the list's rows).
    expect(age?.nextElementSibling, `the mark's box follows the age at ${width} px`).toBe(
      box ?? null
    );
    expect(box, `the mark's box at ${width} px`).toHaveClass("min-w-8", "justify-start");
    expect(box, `the mark's box at ${width} px`).not.toHaveClass("justify-end");
    view.unmount();
  }
});

test("ROW-7 to ROW-10 and CR-23: one name, the ask card's avatars, then +N, replies and the document", () => {
  const shown = threadRecords(decisionsBody[0] as AskThreadRow)[0];
  if (shown?.kind !== "ask" || shown.root.block_artifact === undefined)
    throw new Error("No block ask fixture.");
  const extra = agentsBody.slice(0, 4).map((agent) => ({
    at: shown.lastActivity,
    author: {
      id: agent.session_id,
      kind: "session" as const,
      origin: { session_title: agent.title },
    },
    id: agent.session_id,
  }));
  // A row names the thread's authors (`ThreadRecord.authors`, S9), each writer once, so the
  // crowded record's writers are among its authors as well as its writes.
  const crowded = {
    ...shown,
    authors: [...shown.authors, ...extra.map((write) => write.author)],
    writes: [...shown.writes, ...extra],
  };
  const base = issueDetails().artifacts?.[0];
  if (base === undefined) throw new Error("No document fixture.");
  const name = "weekend-docket-2026-11-07.md";
  const view = drawRow(crowded, {
    artifacts: [{ ...base, id: shown.root.block_artifact.id, name }],
    width: 358,
  });
  expect(view.container.querySelectorAll("[data-thread-person]")).toHaveLength(1);
  expect(view.container.querySelectorAll("[data-thread-avatar]")).toHaveLength(2);
  expect(view.container.querySelectorAll("[data-ask-avatar]")).toHaveLength(3);
  const person = view.container.querySelector("[data-thread-person]");
  expect(person?.textContent).not.toContain(shown.root.author.id);
  expect(person?.getAttribute("title")).toContain(shown.root.author.origin?.session_title ?? "");
  expect(view.container.querySelector("[data-thread-more]")?.textContent).toBe(
    `+${threadRow(crowded, { author: (actor) => actor.id, project: "ACME" }).actors.length - 3}`
  );
  expect(view.container.querySelector("[data-thread-replies]")?.textContent).toBe(
    `· ${shown.replies.length} replies`
  );
  const where = view.container.querySelector("[data-thread-where]");
  expect(where?.textContent).toMatch(/^in .*…$/);
  expect(where?.getAttribute("title")).toBe(name);
  expect(view.container.querySelector("[data-thread-meta]")?.children.length).toBe(6);
});

test("GONE-1 and ROW-2: only a deleted anchor draws a state word, with no block read", () => {
  const block = spyOn(api, "getReferences");
  try {
    for (const [body, state] of [
      [deletedBody, "On deleted text"],
      [changedBody, undefined],
    ] as const) {
      const shown = threadRecords(orphanedRow(body))[0];
      if (shown === undefined) throw new Error("No captured comment.");
      const view = drawRow(shown);
      expect(view.container.querySelector("[data-thread-state]")?.textContent).toBe(state);
      view.unmount();
    }
    expect(block).not.toHaveBeenCalled();
  } finally {
    block.mockRestore();
  }
});

test("ROW-13 to ROW-15: the current row has selected fill, a leading bar and one focusable record link", () => {
  const shown = record("18ddeb81");
  const view = drawRow(shown, { current: true });
  const row = view.container.querySelector("[data-thread-row]");
  expect(row?.getAttribute("aria-current")).toBe("true");
  expect(row?.className).toContain("shadow-[inset_2px");
  const links = view.getAllByRole("link");
  expect(links).toHaveLength(1);
  expect(links[0]?.getAttribute("aria-current")).toBe("page");
  expect(links[0]?.getAttribute("href")).toBe(`/issues/${KEY}/threads/${shown.id}?choice=all`);
  expect(links[0]?.className).toContain("hover:");
  expect(links[0]?.className).toContain("focus-visible:");
});

test("MSG-1: a row names a live role through the same recipient resolver as its record", async () => {
  const shown = record("2dc5b959");
  if (shown.kind !== "message") throw new Error("The fixture is no message.");
  const view = drawRow(shown);
  try {
    const role = (agentsBody[0]?.roles ?? [])[0];
    const title = agentsBody[0]?.title;
    if (role === undefined || title === undefined) throw new Error("No captured role holder.");
    const source = { ...shown, root: { ...shown.root, target: `role:${role}` } };
    view.rerender(
      <MemoryRouter>
        <AppProviders client={view.client}>
          <NoTooltips>
            <ol>
              <ThreadRow href="/threads" issueKey={KEY} mark={undefined} record={source} />
            </ol>
          </NoTooltips>
        </AppProviders>
      </MemoryRouter>
    );
    await waitFor(() =>
      expect(view.container.querySelector("[data-thread-kind]")?.textContent).toBe(
        `Message to ${title}`
      )
    );
  } finally {
    view.unmount();
  }
});
