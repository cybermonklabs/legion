import { beforeAll, expect, mock, spyOn, test } from "bun:test";
import type { Ask, AskRead, AskWithTrees } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { precedes } from "../../__tests__/document-order";
import { issueSummary, pictureDocument } from "../../__tests__/document-rows";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { pickNamed } from "../../__tests__/list-picks";
import {
  answerAskAnswers,
  answerAskHandOns,
  answerIssueComments,
} from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { askThreadQuery, whoAmIQuery } from "../../api/queries";
import { MarkdownTableViewsProvider } from "../../components/markdown-table-state";
import { type PageWords, PageWordsProvider } from "../../components/tooltips";
import { DashboardAskBody } from "../dashboard/DashboardAskBody";
import { rowText } from "../dashboard/row-text";
import { AskCard } from "../inbox/AskCard";
import { answeredAsk, firstAnswer, renderCard, thread } from "../inbox/ask-card-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { askTextSource } from "../refs/text-references";
import { AskCompletionCard } from "./AskCompletionCard";
import { AskHandOn } from "./AskHandOn";
import { AskOptionList } from "./AskOptionList";
import { ASKER, Body, bodyOf, openAsk, refuse } from "./ask-body-fixture";

beforeAll(warmMarkdownRenderer);

function approvalAsk(): Ask {
  return openAsk({
    approval: {
      approved: {
        at: "2026-10-05T14:30:00Z",
        by: { id: "alice", kind: "user" },
        carries_version: null,
        version: 11,
      },
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 12,
      version: 12,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec-md" },
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md (version 12)?",
  });
}

function draw(node: ReactNode, initialThread?: AskRead) {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  if (initialThread !== undefined) {
    queryClient.setQueryData(askThreadQuery(initialThread.ask.id).queryKey, initialThread);
  }
  const { view } = renderCard(node, queryClient);
  return view;
}

const LABEL_TABLE = "| Check |\n| - |\n| Two |\n| One |";
const DESCRIPTION_TABLE = "| Check |\n| - |\n| Delta |\n| Alpha |";
const OPTION_TABLES = [
  { description: DESCRIPTION_TABLE, label: LABEL_TABLE },
  { label: "| Check |\n| - |\n| Zebra |\n| Apple |" },
];

async function checkFieldTableSorts(root: HTMLElement, siblingOption = false) {
  const headerFor = async (name: string) => {
    const table = (await within(root).findByRole("cell", { name })).closest("table");
    if (table === null) throw new Error(`no table contains ${name}`);
    return within(table).getByRole("columnheader", { name: /^Check/u });
  };
  const first = await headerFor("Two");
  const second = await headerFor("Delta");
  const third = siblingOption ? await headerFor("Zebra") : undefined;
  const user = userEvent.setup();
  await user.click(within(first).getByRole("button", { name: "Sort by Check" }));
  await waitFor(() => expect(first).toHaveAttribute("aria-sort", "ascending"));
  await afterFrameAndTasks();
  expect(second).not.toHaveAttribute("aria-sort");
  if (third !== undefined) expect(third).not.toHaveAttribute("aria-sort");
  await user.click(within(second).getByRole("button", { name: "Sort by Check" }));
  await waitFor(() => expect(second).toHaveAttribute("aria-sort", "ascending"));
  expect(first).toHaveAttribute("aria-sort", "ascending");
  if (third !== undefined) expect(third).not.toHaveAttribute("aria-sort");
}

test.each(["active", "quiet", "bare record"] as const)(
  "Dashboard option tables sort by field and option in the %s view",
  async (place) => {
    const ask = openAsk({ options: OPTION_TABLES });
    const view = draw(
      <MarkdownTableViewsProvider>
        {place === "active" ? (
          <DashboardAskBody ask={ask} />
        ) : (
          <AskOptionList
            bare={place === "bare record"}
            options={OPTION_TABLES}
            quiet={place === "quiet"}
            renderText={rowText}
            selected={[]}
            source={askTextSource(ask)}
          />
        )}
      </MarkdownTableViewsProvider>
    );
    try {
      await checkFieldTableSorts(view.container, true);
    } finally {
      view.unmount();
    }
  }
);

test("Dashboard tables in a resolved question and its reason sort independently", async () => {
  const ask = openAsk({
    options: [],
    question: LABEL_TABLE,
    resolution: {
      actor: { id: "alice", kind: "user" },
      at: "2026-10-08T03:00:00Z",
      kind: "declined",
      reason: DESCRIPTION_TABLE,
    },
    state: "resolved",
  });
  const view = draw(
    <MarkdownTableViewsProvider>
      <DashboardAskBody ask={ask} />
    </MarkdownTableViewsProvider>
  );
  try {
    await checkFieldTableSorts(view.container);
  } finally {
    view.unmount();
  }
});

test.each(["answered", "resolved"] as const)(
  "Dashboard keeps current and previous option tables independent in a %s ask with tied edits",
  async (state) => {
    const label = "Run release checks";
    const options = (description: string) => [{ description, label }];
    const editedAt = "2026-10-08T00:40:00Z";
    const fields = { edited_at: editedAt, options: options(LABEL_TABLE) };
    const ask =
      state === "answered"
        ? answeredAsk(fields)
        : openAsk({
            ...fields,
            resolution: {
              actor: { id: "alice", kind: "user" },
              at: "2026-10-08T03:00:00Z",
              kind: "declined",
              reason: "Already handled.",
            },
            state,
          });
    const view = draw(
      <MarkdownTableViewsProvider>
        <DashboardAskBody ask={ask} />
      </MarkdownTableViewsProvider>,
      {
        ...thread(ask),
        edits: [
          {
            description: "| Check |\n| - |\n| Zebra |\n| Apple |",
            question: "| Release |\n| - |\n| West |\n| East |",
          },
          { description: DESCRIPTION_TABLE, question: "| Release |\n| - |\n| South |\n| North |" },
        ].map(({ description, question }) => ({
          at: editedAt,
          edited_by: ASKER,
          previous: {
            multiple: false,
            options: options(description),
            question,
            urgency: "med",
          },
        })),
      }
    );
    try {
      const user = userEvent.setup();
      const history = await within(view.container).findByText("Show 2 previous versions", {
        selector: "summary",
      });
      await user.click(history);
      await checkFieldTableSorts(view.container, true);
      const tableOf = (cell: string) =>
        within(view.container).getByRole("cell", { name: cell }).closest("table");
      const earliest = tableOf("West");
      const latest = tableOf("South");
      if (earliest === null || latest === null) throw new Error("missing earlier question table");
      await user.click(within(earliest).getByRole("button", { name: "Sort by Release" }));
      await waitFor(() =>
        expect(within(earliest).getByRole("columnheader", { name: /^Release/u })).toHaveAttribute(
          "aria-sort",
          "ascending"
        )
      );
      await afterFrameAndTasks();
      expect(within(latest).getByRole("columnheader", { name: /^Release/u })).not.toHaveAttribute(
        "aria-sort"
      );
    } finally {
      view.unmount();
    }
  }
);

test.each(["compact", "framed"] as const)(
  "tied earlier answers keep separate table sorts in the %s ask",
  async (place) => {
    const current = {
      ...firstAnswer,
      at: "2026-10-08T02:00:00Z",
      selected: ["Hold"],
      text: DESCRIPTION_TABLE,
    };
    const ask = answeredAsk({
      answer: current,
      options: [{ label: "Ship **west**" }, { label: "Ship **south**" }, { label: "Hold" }],
      question: LABEL_TABLE,
    });
    const view = draw(
      <MarkdownTableViewsProvider>
        <AskCompletionCard
          answers={[
            {
              ...firstAnswer,
              selected: ["Ship **west**"],
              text: "| Check |\n| - |\n| West |\n| East |",
            },
            {
              ...firstAnswer,
              selected: ["Ship **south**"],
              text: "| Check |\n| - |\n| South |\n| North |",
            },
            current,
          ]}
          artifactSlug={undefined}
          ask={ask}
          edits={[]}
          framed={place === "framed"}
        />
      </MarkdownTableViewsProvider>
    );
    try {
      const scope = within(view.container);
      const questionCell = await scope.findByRole("cell", { name: "Two" });
      const answerCell = await scope.findByRole("cell", { name: "Delta" });
      const summary = scope.getByText("Show 2 earlier answers", { selector: "summary" });
      const history = summary.closest("details");
      const question = questionCell.closest("table");
      const answer = answerCell.closest("table");
      if (history === null || question === null || answer === null) {
        throw new Error("missing completed ask sections");
      }
      const user = userEvent.setup();
      await user.click(summary);
      const archived = within(history);
      const [first, second] = await archived.findAllByRole("table");
      if (first === undefined || second === undefined) throw new Error("missing earlier answers");
      expect(within(first).getByRole("cell", { name: "West" })).toBeInTheDocument();
      expect(within(second).getByRole("cell", { name: "South" })).toBeInTheDocument();
      expect(archived.getByText("west", { selector: "strong" })).toBeInTheDocument();
      expect(archived.getByText("south", { selector: "strong" })).toBeInTheDocument();
      const header = (table: HTMLElement) =>
        within(table).getByRole("columnheader", { name: /^Check/u });
      await user.click(within(first).getByRole("button", { name: "Sort by Check" }));
      await waitFor(() => expect(header(first)).toHaveAttribute("aria-sort", "ascending"));
      await afterFrameAndTasks();
      expect(header(second)).not.toHaveAttribute("aria-sort");
      expect(header(question)).not.toHaveAttribute("aria-sort");
      expect(header(answer)).not.toHaveAttribute("aria-sort");
    } finally {
      view.unmount();
    }
  }
);

test("Dashboard keeps a description table sorted when only its option label changes", async () => {
  const option = { description: DESCRIPTION_TABLE, label: "Smoke checks" };
  const other = { label: "Full checks" };
  const ask = openAsk({ options: [option, other] });
  const card = (record: Ask) => (
    <MarkdownTableViewsProvider>
      <DashboardAskBody ask={record} />
    </MarkdownTableViewsProvider>
  );
  const { view, rerender } = renderCard(card(ask));
  try {
    const scope = within(view.container);
    const original = await scope.findByRole("columnheader", { name: /^Check/u });
    await userEvent.setup().click(within(original).getByRole("button", { name: "Sort by Check" }));
    await waitFor(() => expect(original).toHaveAttribute("aria-sort", "ascending"));

    rerender(
      card({
        ...ask,
        edited_at: "2026-10-08T00:40:00Z",
        options: [{ ...option, label: "Quick checks" }, other],
      })
    );
    const renamed = await scope.findByRole("radio", { name: /^Quick checks/u });
    const row = renamed.closest("label");
    if (row === null) throw new Error("the renamed option did not draw its row");
    const table = await within(row).findByRole("table");
    await waitFor(
      () => {
        expect(within(table).getByRole("columnheader", { name: /^Check/u })).toHaveAttribute(
          "aria-sort",
          "ascending"
        );
        expect(
          [...table.querySelectorAll("[data-markdown-table-projected] td")].map(
            (cell) => cell.textContent
          )
        ).toEqual(["Alpha", "Delta"]);
      },
      { container: table }
    );
  } finally {
    view.unmount();
  }
});

test("block option tables keep their source positions across chosen and unchosen lists", async () => {
  const ask = answeredAsk({
    answer: { ...firstAnswer, selected: ["Quick checks", "Manual checks"], text: null },
    multiple: true,
    options: [
      { description: DESCRIPTION_TABLE, label: "Full checks" },
      { description: LABEL_TABLE, label: "Quick checks" },
      { label: "Manual checks" },
    ],
  });
  const view = draw(
    <MarkdownTableViewsProvider>
      <AskCompletionCard
        artifactSlug={undefined}
        ask={ask}
        edits={[]}
        framed
        renderText={rowText}
      />
    </MarkdownTableViewsProvider>
  );
  try {
    await checkFieldTableSorts(view.container);
  } finally {
    view.unmount();
  }
});

function wordsByKey<Table>(): Table {
  return new Proxy({}, { get: (_table, key) => String(key) }) as Table;
}

const NO_TOOLTIPS: PageWords = {
  ANSWER_LINES: wordsByKey(),
  AUTHOR_KIND_WORDS: wordsByKey(),
  CONTROL_LABELS: wordsByKey(),
  PROPERTY_LABELS: wordsByKey(),
  STATE_LINES: wordsByKey(),
  authorText: { "data-author-text": "" },
  issueStatusWord: (token) => token,
  pageChrome: { "data-page-chrome": "" },
};

test("the question is drawn whole, with its picture", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
    issueSummary([pictureDocument("rollout-png")])
  );
  const view = draw(
    <Body
      ask={openAsk({
        question:
          "Which release path?\n\nThe map shows both.\n\n![Rollout map](dispatch://CORE-1/artifact/rollout-png@v1)",
      })}
    />
  );
  try {
    const body = within(bodyOf(view.container));
    expect(await body.findByText("Which release path?")).toBeTruthy();
    expect(body.getByText("The map shows both.")).toBeTruthy();
    expect(await body.findByRole("img", { name: "Rollout map" })).toBeTruthy();
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("each option keeps its description, its role and the option mark", async () => {
  const single = draw(
    <Body
      ask={openAsk({ options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }] })}
    />
  );
  try {
    const body = within(bodyOf(single.container));
    const ship = await body.findByRole("radio", { name: "Ship Release it" });
    expect(ship).toHaveAttribute("data-ask-option", "");
    expect(await body.findByRole("radio", { name: "Hold" })).toHaveAttribute("data-ask-option", "");
  } finally {
    single.unmount();
  }
  const multiple = draw(<Body ask={openAsk({ multiple: true })} />);
  try {
    const body = within(bodyOf(multiple.container));
    expect(await body.findByRole("checkbox", { name: "Ship" })).toHaveAttribute(
      "data-ask-option",
      ""
    );
  } finally {
    multiple.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("the answer box stands in place under the options with the split button's action, and Save answer beside Cancel while an answer changes", async () => {
  const user = userEvent.setup();
  const open = draw(<Body ask={openAsk()} />);
  try {
    const body = within(bodyOf(open.container));
    const hold = await body.findByRole("radio", { name: "Hold" });
    const box = body.getByRole("textbox", { name: "Ask a question back" });
    expect(box).toHaveAttribute("data-ask-answer", "");
    const action = body.getByRole("button", { name: "Ask back" });
    expect(precedes(hold, box)).toBe(true);
    expect(precedes(box, action)).toBe(true);
    expect(body.queryByRole("button", { name: "Add a note or answer in your own words" })).toBe(
      null
    );
  } finally {
    open.unmount();
  }

  const mine = draw(<Body ask={answeredAsk({ author: ASKER })} />);
  try {
    const body = within(bodyOf(mine.container));
    await user.click(await body.findByRole("button", { name: "Change answer" }));
    const box = within(bodyOf(mine.container)).getByRole("textbox", { name: "Your answer" });
    expect((box as HTMLTextAreaElement).value).toBe("First note");
    const save = within(bodyOf(mine.container)).getByRole("button", { name: "Save answer" });
    const cancel = within(bodyOf(mine.container)).getByRole("button", { name: "Cancel" });
    expect(save.parentElement).toBe(cancel.parentElement);
    expect(precedes(save, cancel)).toBe(true);
  } finally {
    mine.unmount();
  }
});

test("on an ask that offers options the action reads Ask back until an option is picked, and the menu holds no Ask back", async () => {
  const user = userEvent.setup();
  for (const [ask, option] of [
    [openAsk({ id: "ask-options" }), "Hold"],
    [{ ...approvalAsk(), id: "ask-approval" }, "Approve"],
  ] as const) {
    const view = draw(<Body ask={ask} />);
    try {
      const root = bodyOf(view.container);
      const body = within(root);
      await body.findByRole("radio", { name: option });
      const askBack = body.getByRole("button", { name: "Ask back" });
      expect(body.queryByRole("button", { name: "Answer" }), ask.kind).toBe(null);
      expect(askBack).toBeEnabled();
      expect(askBack).toHaveAttribute("aria-disabled", "true");
      expect(askBack).toHaveAccessibleDescription("Write something first.");
      await user.click(askBack);
      expect(askBack).toHaveFocus();
      expect(body.queryByText(/^(Sending…|Answering…|Could not send)/)).toBe(null);
      const box = root.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
      if (box === null) throw new Error("the body draws no answer box");
      expect(box).toHaveAttribute("placeholder", "Ask a question back");
      await user.click(box);
      await user.paste("Can we wait for the freeze?");
      expect(body.getByRole("button", { name: "Ask back" })).not.toHaveAttribute("aria-disabled");
      const items = (await menuOf(user, root)).flat();
      expect(items, ask.kind).not.toContain("Ask back");
      expect(items, ask.kind).toContain("Hand this question to…");
      await user.click(body.getByRole("radio", { name: option }));
      expect(body.getByRole("button", { name: "Answer" })).not.toHaveAttribute("aria-disabled");
      expect(body.queryByRole("button", { name: "Ask back" })).toBe(null);
    } finally {
      view.unmount();
    }
  }
  const other = draw(<Body ask={openAsk({ id: "ask-other" })} />);
  try {
    const body = within(bodyOf(other.container));
    await user.click(await body.findByRole("radio", { name: "Other" }));
    expect(body.getByRole("button", { name: "Answer" })).toHaveAccessibleDescription(
      "Pick an option or write an answer."
    );
    expect(body.queryByRole("button", { name: "Ask back" })).toBe(null);
  } finally {
    other.unmount();
  }
});

test("on an ask with no options Ask back is the split button's menu item, and a question-shaped answer offers Ask back instead and Answer with it anyway", async () => {
  const user = userEvent.setup();
  const posted = answerIssueComments();
  const view = draw(<Body ask={openAsk({ options: [] })} />);
  try {
    const body = within(bodyOf(view.container));
    const answer = await body.findByRole("button", { name: "Answer" });
    expect(answer).toBeEnabled();
    expect(answer).toHaveAttribute("aria-disabled", "true");
    expect(answer).toHaveAccessibleDescription("Pick an option or write an answer.");
    await user.click(answer);
    expect(answer).toHaveFocus();
    await user.click(body.getByRole("button", { name: "More actions" }));
    const item = await within(document.body).findByRole("menuitem", { name: "Ask back" });
    expect(item).toHaveAttribute("aria-disabled", "true");
    expect(item).toHaveAccessibleDescription("Write something first.");
    await user.click(item);
    expect(posted).not.toHaveBeenCalled();
    const box = body.getByRole("textbox", { name: "Your answer" });
    await user.click(box);
    await user.paste("Can we wait for the freeze?");
    expect(body.getByRole("button", { name: "Answer" })).not.toHaveAttribute("aria-disabled");
    await user.click(body.getByRole("button", { name: "Answer" }));
    const choice = await body.findByRole("group", { name: "Your answer reads as a question" });
    expect(within(choice).getByRole("button", { name: "Ask back instead" })).toBeTruthy();
    expect(within(choice).getByRole("button", { name: "Answer with it anyway" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

const HELD_ANSWER_CONTROLS = [
  [
    "outside NoTooltips, Ask back instead keeps the focus while the question is sent",
    "Ask back instead",
  ],
  [
    "outside NoTooltips, a modified Enter in the answer box keeps the focus in the box while the answer is sent",
    "Your answer",
  ],
  [
    "outside NoTooltips, Enter in an option keeps the focus on the option while the answer is sent",
    "Ship",
  ],
] as const;

test.each(HELD_ANSWER_CONTROLS)("%s", async (_title, name) => {
  const user = userEvent.setup();
  const reply = Promise.withResolvers<never>();
  void reply.promise.catch(() => undefined);
  const asksBack = name === "Ask back instead";
  const send = asksBack
    ? answerIssueComments().mockImplementation(() => reply.promise)
    : answerAskAnswers().mockImplementation(() => reply.promise);
  const view = draw(
    <Body ask={openAsk({ id: "held-answer", ...(name === "Ship" ? {} : { options: [] }) })} />
  );
  try {
    const body = within(bodyOf(view.container));
    const sent = () => send.mock.calls.length;
    if (name === "Ship") {
      const option = body.getByRole("radio", { name });
      await user.click(option);
      await pressHeld(user, option, { name, sent });
      expect(option).toBeChecked();
    } else {
      const box = body.getByRole("textbox", { name: "Your answer" });
      await user.type(box, asksBack ? "Can we wait?" : "Wait for the freeze.");
      if (name === "Your answer") {
        await pressHeld(user, box, { name, press: "{Control>}{Enter}{/Control}", sent });
        expect(box).toHaveAttribute("readonly");
      } else {
        await user.click(body.getByRole("button", { name: "Answer" }));
        const button = body.getByRole("button", { name });
        await pressHeld(user, button, { name, sent });
        expect(button).toHaveAccessibleName("Sending…");
      }
    }
  } finally {
    await act(async () => reply.reject(new ApiError(403, { error: "Not allowed" })));
    view.unmount();
  }
});

for (const [name, ask, pick] of [
  ["an ask with no options", openAsk({ id: "ask-b-none", options: [] }), undefined],
  ["an ask with options and a pick", openAsk({ id: "ask-b-options" }), "Hold"],
] as const) {
  test(`on ${name}, the menu's Ask back sends the box as a question back at once`, async () => {
    const user = userEvent.setup();
    const posted = answerIssueComments();
    const view = draw(<Body ask={ask} />);
    try {
      const root = bodyOf(view.container);
      const body = within(root);
      if (pick !== undefined) await user.click(await body.findByRole("radio", { name: pick }));
      const action = await body.findByRole("button", { name: "Answer" });
      const box = body.getByRole("textbox", { name: "Your answer" });
      await user.click(box);
      await user.paste("Can we wait for the freeze?");
      await user.click(body.getByRole("button", { name: "More actions" }));
      await user.click(await within(document.body).findByRole("menuitem", { name: "Ask back" }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      expect(posted.mock.calls[0]?.[1]).toEqual({
        ask_id: ask.id,
        body: "Can we wait for the freeze?",
      });
      expect(action).toHaveTextContent(/^(Answer|Answering…)/);
      expect(body.queryByRole("button", { name: "Ask back" })).toBe(null);
    } finally {
      view.unmount();
    }
  });
}

test.each(["after the reader acted elsewhere", "with no act of the reader's since"] as const)(
  "Ask back instead drawn again for the kept choice, %s, takes no focus",
  async (since) => {
    const user = userEvent.setup();
    const draft = "Can we try the smaller batch first?";
    const open = openAsk({ options: [] });
    const withdrawn = openAsk({
      resolution: {
        actor: { id: "bob", kind: "user" },
        at: "2026-10-08T03:00:00Z",
        kind: "withdrawn",
        reason: "Withdrawn by the close of CORE-1.",
      },
      options: [],
      state: "resolved",
    });
    const held: { reopen?: (isOpen: boolean) => void } = {};
    function Reopened(): ReactNode {
      const [isOpen, setOpen] = useState(true);
      held.reopen = setOpen;
      return (
        <>
          {}
          {isOpen ? <button type="button">Edit title</button> : null}
          <Body ask={isOpen ? open : withdrawn} />
        </>
      );
    }
    const view = draw(<Reopened />);
    try {
      const page = within(view.container);
      await user.click(await page.findByRole("textbox", { name: "Your answer" }));
      await user.paste(draft);
      await user.click(page.getByRole("button", { name: "Answer" }));
      const offered = await page.findByRole("button", { name: "Ask back instead" });
      expect(offered, "the reader's own submit gave Ask back instead no focus").toHaveFocus();

      if (since === "after the reader acted elsewhere") {
        await user.click(page.getByRole("button", { name: "Edit title" }));
      }
      act(() => held.reopen?.(false));
      expect(page.queryByRole("button", { name: "Ask back instead" })).toBe(null);
      expect(document.activeElement, "the close did not leave the focus on the body").toBe(
        document.body
      );

      act(() => held.reopen?.(true));
      await page.findByRole("button", { name: "Ask back instead" });
      expect(page.getByRole<HTMLTextAreaElement>("textbox", { name: "Your answer" }).value).toBe(
        draft
      );
      expect(document.activeElement, "Ask back instead drawn again took the focus").toBe(
        document.body
      );
    } finally {
      view.unmount();
    }
  }
);

test("an approval request draws its mark, its document, Approve and Request changes, and the approval it follows with Show diff", async () => {
  const view = draw(<Body ask={approvalAsk()} kindWords />);
  try {
    const body = within(bodyOf(view.container));
    expect(body.getByText("Approval requested")).toBeTruthy();
    expect(body.getByRole("link", { name: /spec\.md/ })).toBeTruthy();
    expect(await body.findByRole("radio", { name: "Approve" })).toBeTruthy();
    expect(await body.findByRole("radio", { name: "Request changes" })).toBeTruthy();
    expect(body.queryByRole("radio", { name: "Other" })).toBe(null);
    const line = body.getByText(/^Approved at version 11 on/);
    expect(line.textContent).toBe("Approved at version 11 on 2026-10-05 by alice");
    expect(body.getByRole("button", { name: "Show diff" })).toBeTruthy();
    expect(body.queryByRole("button", { name: "Decline to answer" })).toBe(null);
  } finally {
    view.unmount();
  }
});

test.each([
  ["main", null],
  ["page", "page"],
] as const)("Show diff in the %s palette is marked with %p", (palette, mark) => {
  const view = draw(<DashboardAskBody ask={approvalAsk() as AskWithTrees} palette={palette} />);
  try {
    const show = within(view.container).getByRole("button", { name: "Show diff" });
    expect(show.getAttribute("data-palette")).toBe(mark);
  } finally {
    view.unmount();
  }
});

test("an anchored ask draws its quote and its document, and a block ask its Open in document link", async () => {
  const anchored = draw(
    <Body
      ask={{
        ...openAsk({
          anchor: {
            artifact_id: "artifact-design",
            block_id: "section-1",
            mark_id: "mark-1",
            orphaned: false,
            quote: "The chosen passage.",
            version: 1,
          },
        }),
        anchor_artifact: {
          name: "Design notes",
          primary: false,
          project: "CORE",
          slug: "design-notes",
        },
      }}
    />
  );
  try {
    const body = within(bodyOf(anchored.container));
    expect(body.getByRole("link", { name: "Design notes" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/artifacts/design-notes#b-section-1"
    );
    expect(body.getByText("The chosen passage.")).toBeTruthy();
  } finally {
    anchored.unmount();
  }
  const documentRead = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue({
    blocks: [],
    markdown: "",
  } as never);
  const block = draw(
    <Body
      ask={openAsk({
        block_artifact: { id: "artifact-design", primary: false, slug: "design-notes" },
        block_id: "decision-1",
      })}
    />
  );
  try {
    expect(
      within(bodyOf(block.container)).getByRole("link", { name: "Open in document" })
    ).toHaveAttribute("href", "/issues/CORE-1/artifacts/design-notes#b-decision-1");
    await waitFor(() => expect(documentRead).toHaveBeenCalledWith("artifact-design"));
  } finally {
    block.unmount();
    documentRead.mockRestore();
  }
});

test("an open question names whose turn it is only where it is not the reader's, and its menu holds Hand this question to… and Decline to answer", async () => {
  const user = userEvent.setup();
  const mine = draw(<Body ask={openAsk({ waiting_on_person: "alice" })} />);
  try {
    const body = within(bodyOf(mine.container));
    await body.findByRole("radio", { name: "Hold" });
    expect(body.queryByTestId("turn-ask-1")).toBe(null);
    expect(body.queryByText(/Asked of/)).toBe(null);
    expect(body.queryByRole("combobox", { name: "Hand this question to" })).toBe(null);
    expect(body.queryByRole("button", { name: "Decline to answer" })).toBe(null);
    await user.click(body.getByRole("button", { name: "More actions" }));
    const page = within(document.body);
    expect(await page.findByRole("menuitem", { name: "Hand this question to…" })).toBeTruthy();
    expect(page.getByRole("menuitem", { name: "Decline to answer" })).toBeTruthy();
  } finally {
    mine.unmount();
  }
  const theirs = draw(<Body ask={openAsk({ waiting_on: "agent" })} />);
  try {
    const body = within(bodyOf(theirs.container));
    expect((await body.findByTestId("turn-ask-1")).textContent).toBe("Waiting on carol");
  } finally {
    theirs.unmount();
  }
  const handedOn = draw(
    <Body
      ask={openAsk({
        asked_of: "bob",
        asked_of_at: "2026-10-08T00:10:00Z",
        asked_of_by: "dana",
        waiting_on_person: "bob",
      })}
    />
  );
  try {
    const body = bodyOf(handedOn.container);
    expect((await within(body).findByTestId("turn-ask-1")).textContent).toBe("Waiting on bob,");
    expect(body.querySelector("[data-ask-handed-on]")?.textContent).toMatch(/^handed on by dana /);
  } finally {
    handedOn.unmount();
  }
});

test("the outline frame draws no line of whose turn it is: the row's by-line says it, so the card's height does not change with the turn", async () => {
  const outline = draw(<Body ask={openAsk({ waiting_on: "agent" })} frame="outline" />);
  try {
    const body = bodyOf(outline.container);
    await within(body).findByRole("radio", { name: "Hold" });
    expect(within(body).queryByTestId("turn-ask-1")).toBe(null);
    expect(body.querySelector("[data-ask-turn-region] p")).toBe(null);
  } finally {
    outline.unmount();
  }
});

test("the hand-on list heads its people with Nobody, picked where the ask names nobody and taken by no press", async () => {
  const user = userEvent.setup();
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const handAskTo = answerAskHandOns().mockImplementation(refuse);
  const view = draw(<AskHandOn ask={openAsk()} assignee={null} />);
  const page = within(document.body);
  try {
    await user.click(
      within(view.container).getByRole("button", { name: pickNamed("Hand this question to") })
    );
    const list = await page.findByRole("listbox", { name: "Hand this question to options" });
    await within(list).findByRole("option", { name: "bob" });
    const nobody = within(list).getByRole("option", { name: "Nobody" });
    expect(within(list).getAllByRole("option")[0]).toBe(nobody);
    expect(nobody).toHaveAttribute("aria-disabled", "true");
    expect(nobody).toHaveAttribute("aria-selected", "true");
    await user.click(nobody);
    expect(page.getByRole("listbox", { name: "Hand this question to options" })).toBe(list);
    expect(handAskTo).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    handAskTo.mockRestore();
    listUsers.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("a settled ask draws its record, with its badge, inside the element its test id names", async () => {
  const declined = draw(
    <Body
      ask={openAsk({
        resolution: {
          actor: { id: "alice", kind: "user" },
          at: "2026-10-08T03:00:00Z",
          kind: "declined",
          reason: "Not mine to answer.",
        },
        state: "resolved",
      })}
    />
  );
  try {
    const record = within(declined.container).getByTestId("ask-ask-1");
    expect(record.querySelector("[data-ask-body]")).not.toBe(null);
    expect(within(record).getByTestId("ask-resolution-badge").textContent).toBe("Declined");
    expect(within(record).queryByRole("textbox")).toBe(null);
  } finally {
    declined.unmount();
  }
  const answered = draw(<Body ask={answeredAsk({ author: ASKER })} />);
  try {
    const record = within(answered.container).getByTestId("ask-ask-1");
    expect(record.querySelector("[data-ask-body]")).not.toBe(null);
    expect(record.textContent).toContain("Answered by");
    expect(within(record).getByRole("button", { name: "Change answer" })).toBeTruthy();
  } finally {
    answered.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("the first line draws the kind, the author and the time on a line of its own above the question", async () => {
  const card = draw(<Body ask={approvalAsk()} kindWords />);
  try {
    const body = bodyOf(card.container);
    const words = await within(body).findByText("Approve spec.md (version 12)?");
    const kind = within(body).getByText("question", { exact: true });
    const end = kind.closest<HTMLElement>("[data-ask-card-end]");
    if (end === null) throw new Error("the kind stands in no line");
    expect(end.parentElement?.contains(words)).toBe(true);
    expect(end.contains(words)).toBe(false);
    expect(precedes(end, words)).toBe(true);
    const mark = within(end).getByText("Approval requested");
    const author = within(end).getByText("carol");
    const time = end.querySelector("time");
    if (time === null) throw new Error("the first line draws no time");
    expect(precedes(mark, kind)).toBe(true);
    expect(precedes(kind, author)).toBe(true);
    expect(precedes(author, time)).toBe(true);
    expect(body.querySelector("time")).toBe(time);
    expect(body.querySelector("[data-ask-bullet]")).not.toBe(null);
  } finally {
    card.unmount();
  }

  const block = draw(<Body ask={openAsk()} frame="block" />);
  try {
    const body = within(bodyOf(block.container));
    await body.findByRole("radio", { name: "Ship" });
    expect(body.queryByText("Which release path?")).toBe(null);
    expect(body.queryByText("question", { exact: true })).toBe(null);
    expect(body.getByText("carol")).toBeTruthy();
    expect(bodyOf(block.container).querySelector("time")).not.toBe(null);
    expect(bodyOf(block.container).querySelector("[data-ask-bullet]")).toBe(null);
  } finally {
    block.unmount();
  }
});

test("the outline frame draws the question as plain rows: no header, quiet options, an answer box with no frame of its own and small controls", async () => {
  const outline = draw(<Body ask={openAsk()} frame="outline" />);
  try {
    const body = bodyOf(outline.container);
    const ship = await within(body).findByRole("radio", { name: "Ship" });
    expect(body.querySelector("[data-ask-header]")).toBe(null);
    expect(ship.className).toContain("size-3");
    expect(body.querySelector("[data-ask-answer]")?.hasAttribute("data-design-focus")).toBe(false);
    expect(body.querySelector("[data-ask-action]")?.className).toContain("min-h-[26px]");
  } finally {
    outline.unmount();
  }
  const block = draw(<Body ask={openAsk()} frame="block" />);
  try {
    const body = bodyOf(block.container);
    const ship = await within(body).findByRole("radio", { name: "Ship" });
    expect(body.querySelector("[data-ask-header]")).not.toBe(null);
    expect(ship.className).toContain("size-4");
    expect(body.querySelector("[data-ask-answer]")?.hasAttribute("data-design-focus")).toBe(true);
    expect(body.querySelector("[data-ask-action]")?.className).toContain("min-h-[42px]");
  } finally {
    block.unmount();
  }
});

test("an answered question in the outline frame draws no record card; the block frame keeps it", async () => {
  const block = draw(<Body ask={answeredAsk()} frame="block" />);
  try {
    await waitFor(() => expect(block.container.querySelector("[data-ask-record]")).not.toBe(null));
  } finally {
    block.unmount();
  }
  const outline = draw(<Body ask={answeredAsk()} frame="outline" />);
  try {
    await act(async () => {});
    expect(outline.container.querySelector("[data-ask-record]")).toBe(null);
  } finally {
    outline.unmount();
  }
});

test("inside NoTooltips no time carries a title", async () => {
  const outside = draw(<Body ask={approvalAsk()} />);
  try {
    const body = bodyOf(outside.container);
    await within(body).findByRole("radio", { name: "Approve" });
    const times = [...body.querySelectorAll("time")];
    expect(times).toHaveLength(2);
    for (const time of times) expect(time.hasAttribute("title")).toBe(true);
  } finally {
    outside.unmount();
  }
  const inside = draw(
    <PageWordsProvider words={NO_TOOLTIPS}>
      <Body ask={approvalAsk()} />
    </PageWordsProvider>
  );
  try {
    const body = bodyOf(inside.container);
    await within(body).findByRole("radio", { name: "Approve" });
    const times = [...body.querySelectorAll("time")];
    expect(times).toHaveLength(2);
    for (const time of times) expect(time.hasAttribute("title")).toBe(false);
  } finally {
    inside.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("the urgency word stands beside the kind where the caller sets it, and nowhere else", async () => {
  const set = draw(<Body ask={openAsk({ urgency: "high" })} kindWords />);
  try {
    const body = bodyOf(set.container);
    const kind = await within(body).findByText("question", { exact: true });
    const high = within(body).getByText("High", { exact: true });
    expect(high.parentElement).toBe(kind.parentElement);
    expect(high.nextElementSibling?.nextElementSibling).toBe(kind);
  } finally {
    set.unmount();
  }
  const unset = draw(<Body ask={openAsk({ urgency: "high" })} />);
  try {
    const body = bodyOf(unset.container);
    await within(body).findByText("question", { exact: true });
    expect(within(body).queryByText("High", { exact: true })).toBe(null);
  } finally {
    unset.unmount();
  }
  const med = draw(<Body ask={openAsk({ urgency: "med" })} kindWords />);
  try {
    const body = bodyOf(med.container);
    await within(body).findByText("question", { exact: true });
    expect(within(body).queryByText("Medium", { exact: true })).toBe(null);
  } finally {
    med.unmount();
  }
});

async function menuOf(user: UserEvent, body: HTMLElement): Promise<string[][]> {
  await user.click(within(body).getByRole("button", { name: "More actions" }));
  const menu = await within(document.body).findByRole("menu", { name: "More actions" });
  const groups = Array.from(menu.querySelectorAll("[data-ask-menu] > div"), (group) =>
    Array.from(
      group.querySelectorAll<HTMLElement>("[role=menuitem]"),
      (item) => item.getAttribute("aria-label") ?? ""
    )
  );
  await user.keyboard("{Escape}");
  return groups;
}

const HOSTS: readonly { readonly name: string; readonly draw: (ask: Ask) => ReactNode }[] = [
  {
    draw: (ask) => <AskCard ask={ask} initialThread={thread(ask)} />,
    name: "the Inbox row",
  },
  {
    draw: (ask) => <AskCard ask={ask} initialThread={thread(ask)} variant="full" />,
    name: "the reading pane",
  },
  {
    draw: (ask) => <AskCard ask={ask} initialThread={thread(ask)} thread="inline" variant="full" />,
    name: "a reply thread's question card",
  },
  {
    draw: (ask) => (
      <AskCard
        ask={ask}
        initialThread={thread(ask)}
        markRead
        thread="collapsed"
        variant="compact"
      />
    ),
    name: "the Conversation tab",
  },
  {
    draw: (ask) => <AskCard ask={ask} documentLink={false} markRead variant="compact" />,
    name: "the margin",
  },
  {
    draw: (ask) => (
      <AskCard ask={ask} frame="block" markRead thread="collapsed" variant="compact" />
    ),
    name: "a decision block",
  },
  {
    draw: (ask) => <DashboardAskBody ask={ask as AskWithTrees} palette="main" />,
    name: "Dashboard's waiting list",
  },
  {
    draw: (ask) => (
      <PageWordsProvider words={NO_TOOLTIPS}>
        <DashboardAskBody ask={ask as AskWithTrees} palette="page" />
      </PageWordsProvider>
    ),
    name: "a Dashboard thread item",
  },
  {
    draw: (ask) => (
      <PageWordsProvider words={NO_TOOLTIPS}>
        <DashboardAskBody ask={ask as AskWithTrees} palette="page" />
      </PageWordsProvider>
    ),
    name: "the outline page's thread record",
  },
];

test("AskBody draws the split button on every host", async () => {
  const user = userEvent.setup();
  const asks = [
    {
      action: "Ask back",
      ask: openAsk(),
      menu: [
        ["Rewrite", "Rewrite with instructions…", "Hand this question to…"],
        ["Decline to answer"],
        ["Define selected words"],
      ],
    },
    {
      action: "Ask back",
      ask: approvalAsk(),
      menu: [["Hand this question to…"], ["Define selected words"]],
    },
    {
      action: "Answer",
      ask: openAsk({ id: "ask-free", options: [] }),
      menu: [
        ["Rewrite", "Rewrite with instructions…", "Ask back", "Hand this question to…"],
        ["Decline to answer"],
        ["Define selected words"],
      ],
    },
  ];
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id) => {
    const drawn = asks.find((one) => one.ask.id === id)?.ask ?? openAsk();
    return thread(drawn);
  });
  try {
    for (const host of HOSTS) {
      for (const { action, ask, menu } of asks) {
        const view = draw(host.draw(ask));
        try {
          const body = bodyOf(view.container);
          const named = `${host.name}, ${ask.kind} with ${ask.options?.length ?? 0} options`;
          expect(
            await within(body).findAllByRole("button", { name: "More actions" }),
            host.name
          ).toHaveLength(1);
          expect(within(body).getByRole("button", { name: action }), named).toBeTruthy();
          expect(await menuOf(user, body), named).toEqual(menu);
        } finally {
          view.unmount();
        }
      }
    }

    const answered = answeredAsk({ author: ASKER });
    const change = draw(<AskCard ask={answered} initialThread={thread(answered)} mode="change" />);
    try {
      const body = within(change.container);
      expect(await body.findByRole("button", { name: "Save answer" })).toBeTruthy();
      expect(body.queryByRole("button", { name: "More actions" })).toBe(null);
    } finally {
      change.unmount();
    }
  } finally {
    getAsk.mockRestore();
  }
});

test("a Rewrite failed badge on an answered ask offers no retry and no Try again (r)", async () => {
  const user = userEvent.setup();
  const rewriteAsk = spyOn(api, "rewriteAsk").mockImplementation(refuse);
  const answered = answeredAsk({
    author: ASKER,
    rewrite: {
      at: "2026-10-05T14:30:00Z",
      by: "person",
      original: { body: "Which service moves first?" },
      reason: "Model timed out.",
      state: "failed",
    },
  });
  const view = draw(<AskCard ask={answered} initialThread={thread(answered)} mode="change" />);
  try {
    const badge = await within(view.container).findByRole("button", { name: "Rewrite failed" });
    expect(within(badge).getByTitle("Model timed out.")).toBeTruthy();
    expect(badge).toHaveAccessibleDescription("Model timed out.");
    expect(badge, "a badge with nothing to press").toHaveAttribute("aria-disabled", "true");
    await user.click(badge);
    expect(rewriteAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
  }
});

test("after a failed rewrite press, an ask read with a later rewrite shows that rewrite", async () => {
  const user = userEvent.setup();
  const rewrite = mock(() => Promise.reject(new Error("Quota exceeded")));
  const initial = openAsk();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const { rerender, view } = renderCard(<Body ask={initial} rewrite={rewrite} />, queryClient);
  try {
    const body = bodyOf(view.container);
    await user.click(within(body).getByRole("button", { name: "More actions" }));
    await user.click(within(document.body).getByRole("menuitem", { name: "Rewrite" }));

    const failed = await within(body).findByRole("button", { name: "Rewrite failed" });
    expect(within(failed).getByTitle(/Quota exceeded/)).toBeTruthy();
    expect(rewrite).toHaveBeenCalledTimes(1);

    const updated = openAsk({
      question: "Clearer wording of the question.",
      rewrite: {
        at: new Date(Date.now() + 60_000).toISOString(),
        by: "person",
        original: { body: initial.question },
        state: "rewritten",
      },
    });
    rerender(<Body ask={updated} rewrite={rewrite} />);
    expect(await within(body).findByRole("button", { name: "Rewritten" })).toBeTruthy();
    expect(within(body).queryByRole("button", { name: "Rewrite failed" })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a Rewrite on a Dispatch with no model for it ends after one request, and its badge says why", async () => {
  const user = userEvent.setup();
  const reason = "this deployment sets no model group for Rewrite and Define";
  const rewrite = mock(() =>
    Promise.reject(new ApiError(503, { code: "REWRITE_NO_MODEL", error: reason }))
  );
  const view = draw(<Body ask={openAsk()} rewrite={rewrite} />);
  try {
    const body = bodyOf(view.container);
    await user.click(within(body).getByRole("button", { name: "More actions" }));
    await user.click(within(document.body).getByRole("menuitem", { name: "Rewrite" }));
    const failed = await within(body).findByRole("button", { name: "Rewrite failed" });
    expect(within(failed).getByTitle(new RegExp(reason))).toBeTruthy();
    expect(rewrite).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});
