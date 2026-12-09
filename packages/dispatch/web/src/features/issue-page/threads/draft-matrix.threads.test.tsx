/**
 * The draft matrix, Threads' opened record (dispatch://INFRA-5704, decision 506). A draft lives
 * at its box's own address: a reply box's under the entry it answers, the box at the foot's under
 * the record, an edit's under its comment. A box drawn for another entry or record does not
 * inherit it, and the box drawn again at its address shows it.
 *
 * | Move                                                      | reply box | foot box | edit  |
 * | --------------------------------------------------------- | --------- | -------- | ----- |
 * | A reply box goes for another entry's, then opens again    | typed     | -        | -     |
 * | The reader leaves a reply box, then opens it again        | typed     | -        | -     |
 * | The box at the foot and a reply box keep their own drafts | typed     | typed    | -     |
 * | Another record opens, then the record again               | typed     | typed    | typed |
 * | The column narrows below 1,304 px, then widens            | -         | typed    | -     |
 * | New thread opens, then the record again                   | -         | typed    | -     |
 * | The thread New thread sent, then a page holds it          | -         | typed    | -     |
 * | An edit goes for a reply box, then opens again            | -         | -        | typed |
 * | The page reloaded, then back                              | -         | typed    | typed |
 * | The thread order turns, then turns back                   | -         | typed    | -     |
 * | The reader goes back to the list, then the record again   | -         | typed    | -     |
 * | The address focuses an entry of the record, then none     | typed     | typed    | -     |
 *
 * New thread's post box (content NEW-3) keeps its words under its own send name, held by the box
 * itself (`PostBox`'s `hostDraft`), whichever agent the chooser names:
 *
 * | Move                                                      | post box |
 * | --------------------------------------------------------- | -------- |
 * | The reader turns to the message, then to the post again   | typed    |
 * | New thread leaves, then opens again                       | typed    |
 * | Another agent is chosen                                   | typed    |
 * | A record opens, then New thread again                     | typed    |
 * | The reader discards the post, then New thread again       | typed    |
 * | The page reloaded, then back                              | typed    |
 *
 * `draft-matrix.threads.coverage.ts` ties each census item of these boxes to the cell that
 * matches it, or to one of its numbered reasons. Two rows match no census item: the column that
 * narrows below 1,304 px, and the thread New thread sent. They are view regressions the matrix
 * holds beyond the census.
 */
import { beforeAll, expect, spyOn, test } from "bun:test";
import type { CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import { act, getConfig, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import {
  BODY,
  endAsAReload,
  newQueryClient,
  signedInAsReader,
} from "../../../__tests__/draft-matrix-fixture";
import { plannerAgent } from "../../../__tests__/search-fixture";
import { api } from "../../../api/client";
import type { Message } from "../../../api/types";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import commentsInBody from "./fixtures/comments-in.json";
import messageCreatedBody from "./fixtures/message-created.json";
import messagesInBody from "./fixtures/messages-in.json";
import type { EntryFocus } from "./thread-address";
import {
  answerThreads,
  drawThreads,
  KEY,
  stubColumn,
  stubWindow,
  threadsAt,
} from "./threads-view-fixture";

const HOST = "Threads record";
const COMMENTS = (commentsInBody as unknown as CommentThreadPage).threads ?? [];

/** The reader's remark and the reader's comment on the spec's text: two records whose roots
 *  are the reader's own, each with replies. */
const REMARK = COMMENTS.find((row) => row.comment.body.startsWith("The list should name"));
const TEXT = COMMENTS.find((row) => row.comment.body.startsWith("Is a tie broken"));
const REMARK_ID = REMARK?.comment.id ?? "";
const TEXT_ID = TEXT?.comment.id ?? "";
const REPLY_ID = REMARK?.replies?.[0]?.id ?? "";

const entry = (id: string) => {
  const found = document.querySelector<HTMLElement>(`[data-thread-entry="${id}"]`);
  if (found === null) throw new Error(`The record draws no entry ${id}.`);
  return found;
};
const boxOf = (which: string) =>
  document.querySelector<HTMLElement>(`[data-thread-box="${which}"]`) ?? undefined;
const field = (which: string) =>
  within(boxOf(which) ?? document.body).getByRole<HTMLTextAreaElement>("textbox", {
    name: CONTROL_LABELS.reply,
  });
const editField = (id: string) =>
  within(entry(id)).getByRole<HTMLTextAreaElement>("textbox", { name: "Edit comment" });

async function opened(id: string): Promise<void> {
  await waitFor(() =>
    expect(document.querySelector("[data-thread-record]")).toHaveAttribute("data-thread-record", id)
  );
  await waitFor(() => expect(boxOf("foot") ?? boxOf(id)).toBeDefined());
}

async function press(user: UserEvent, id: string, name: string): Promise<void> {
  await user.click(within(entry(id)).getByRole("button", { name }));
}

async function write(user: UserEvent, target: HTMLTextAreaElement, words = BODY): Promise<void> {
  await user.click(target);
  await user.paste(words);
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

// A question's record is the ask card, whose thread draws no reply control of its own (the
// design's 9.1), so only a comment thread's entries open a reply box.
test(`${HOST} · a reply box goes for another entry's, then opens again · comment · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt(REMARK_ID));
  try {
    await opened(REMARK_ID);
    await press(user, REMARK_ID, CONTROL_LABELS.reply);
    await write(user, field(REMARK_ID));
    await press(user, REPLY_ID, CONTROL_LABELS.reply);
    expect(boxOf(REMARK_ID)).toBeUndefined();
    expect(field(REPLY_ID).value).toBe("");
    await press(user, REMARK_ID, CONTROL_LABELS.reply);
    expect(field(REMARK_ID).value).toBe(BODY);
  } finally {
    drawn.done();
    window.restore();
  }
});

test(`${HOST} · the reader leaves a reply box, then opens it again · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt(REMARK_ID));
  try {
    await opened(REMARK_ID);
    await press(user, REPLY_ID, CONTROL_LABELS.reply);
    await write(user, field(REPLY_ID));
    await user.click(
      within(boxOf(REPLY_ID) as HTMLElement).getByRole("button", { name: "Cancel reply" })
    );
    expect(boxOf(REPLY_ID)).toBeUndefined();
    await press(user, REPLY_ID, CONTROL_LABELS.reply);
    expect(field(REPLY_ID).value).toBe(BODY);
  } finally {
    drawn.done();
    window.restore();
  }
});

test(`${HOST} · the box at the foot and a reply box keep their own drafts · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt(REMARK_ID));
  try {
    await opened(REMARK_ID);
    await write(user, field("foot"));
    await press(user, REMARK_ID, CONTROL_LABELS.reply);
    expect(field(REMARK_ID).value, "the root's reply box took the foot's draft").toBe("");
    await write(user, field(REMARK_ID), "Another draft");
    expect(boxOf("foot"), "a second box stayed mounted").toBeUndefined();
    await user.click(
      within(boxOf(REMARK_ID) as HTMLElement).getByRole("button", { name: "Cancel reply" })
    );
    expect(field("foot").value).toBe(BODY);
    await press(user, REMARK_ID, CONTROL_LABELS.reply);
    expect(field(REMARK_ID).value).toBe("Another draft");
  } finally {
    drawn.done();
    window.restore();
  }
});

for (const box of ["foot", "reply", "edit"] as const) {
  test(`${HOST} · another record opens, then the record again · ${box} · typed`, async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(REMARK_ID));
    const shown = (): HTMLTextAreaElement =>
      box === "foot" ? field("foot") : box === "reply" ? field(REPLY_ID) : editField(REMARK_ID);
    const open = async (): Promise<void> => {
      if (box === "reply") await press(user, REPLY_ID, CONTROL_LABELS.reply);
      if (box === "edit") await press(user, REMARK_ID, CONTROL_LABELS.edit);
    };
    try {
      await opened(REMARK_ID);
      await open();
      const before = shown().value;
      await write(user, shown());
      drawn.go(threadsAt(TEXT_ID));
      await opened(TEXT_ID);
      expect(field("foot").value, "another record's box took the draft").toBe("");
      drawn.go(threadsAt(REMARK_ID));
      await opened(REMARK_ID);
      await open();
      expect(shown().value).toBe(`${before}${BODY}`);
    } finally {
      drawn.done();
      window.restore();
    }
  });
}

// Content LS-4 and section 14: Threads shows one column under a 1,304 px column, the 358 px a
// 390 px window leaves it, and the record beside the list from it, the 2,088 px of a 2560 px window.
test(`${HOST} · the column narrows below 1,304 px, then widens · typed`, async () => {
  const window = stubWindow(1440);
  const column = stubColumn(2088);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt(REMARK_ID));
  try {
    await opened(REMARK_ID);
    await write(user, field("foot"));
    window.resize(390);
    column.resize(358);
    expect(screen.getByRole("button", { name: THREADS_WORDS.back_to_list })).toBeTruthy();
    expect(field("foot").value).toBe(BODY);
    window.resize(2560);
    column.resize(2088);
    expect(document.querySelector("[data-thread-list]")).not.toBeNull();
    expect(field("foot").value).toBe(BODY);
  } finally {
    drawn.done();
    column.restore();
    window.restore();
  }
});

test(`${HOST} · New thread opens, then the record again · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt(REMARK_ID));
  try {
    await opened(REMARK_ID);
    await write(user, field("foot"));
    await user.click(screen.getByRole("button", { name: THREADS_WORDS.new_thread }));
    await waitFor(() => expect(document.querySelector("[data-thread-record]")).toBeNull());
    drawn.go(threadsAt(REMARK_ID));
    await opened(REMARK_ID);
    expect(field("foot").value).toBe(BODY);
  } finally {
    drawn.done();
    window.restore();
  }
});

test(`${HOST} · the thread New thread sent, then a page holds it · typed`, async () => {
  const window = stubWindow(1440);
  const created = messageCreatedBody as unknown as Message;
  const page = messagesInBody as unknown as MessageThreadPage;
  // Once the case says the page holds the new thread, the messages' first page answers it first,
  // as the server orders a page by last activity.
  let held = false;
  answerThreads({
    messages: () =>
      held
        ? {
            ...page,
            threads: [
              { last_activity_at: created.created_at, message: created, replies: [] },
              ...(page.threads ?? []),
            ],
          }
        : page,
  });
  const create = spyOn(api, "createMessage").mockResolvedValue(created as never);
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt());
  const agents = spyOn(api, "listAgents").mockResolvedValue([plannerAgent()]);
  try {
    await user.click(await screen.findByRole("button", { name: THREADS_WORDS.new_thread }));
    await user.click(await screen.findByRole("option", { name: /^Planner\b/ }));
    await write(
      user,
      screen.getByRole("textbox", { name: THREADS_WORDS.message_box }),
      "To the planner."
    );
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.send }));
    await opened(created.id);
    expect(
      document.querySelector(`[data-thread-row="${created.id}"]`),
      "a page held the new thread before the case said so"
    ).toBeNull();
    await write(user, field("foot"));
    held = true;
    await act(async () => {
      await drawn.client.invalidateQueries({ queryKey: ["issue-messages", KEY] });
    });
    await waitFor(() =>
      expect(document.querySelector(`[data-thread-row="${created.id}"]`)).not.toBeNull()
    );
    expect(field("foot").value).toBe(BODY);
  } finally {
    create.mockRestore();
    agents.mockRestore();
    drawn.done();
    window.restore();
  }
});

test(`${HOST} · an edit goes for a reply box, then opens again · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt(REMARK_ID));
  try {
    await opened(REMARK_ID);
    await press(user, REMARK_ID, CONTROL_LABELS.edit);
    const before = editField(REMARK_ID).value;
    await write(user, editField(REMARK_ID));
    await press(user, REPLY_ID, CONTROL_LABELS.reply);
    expect(within(entry(REMARK_ID)).queryByRole("textbox")).toBeNull();
    await press(user, REMARK_ID, CONTROL_LABELS.edit);
    expect(editField(REMARK_ID).value).toBe(`${before}${BODY}`);
  } finally {
    drawn.done();
    window.restore();
  }
});

for (const box of ["reply", "edit"] as const) {
  test(`${HOST} · the page reloaded, then back · ${box} · typed`, async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    let drawn = drawThreads(threadsAt(REMARK_ID));
    try {
      await opened(REMARK_ID);
      if (box === "edit") await press(user, REMARK_ID, CONTROL_LABELS.edit);
      const shown = () => (box === "reply" ? field("foot") : editField(REMARK_ID));
      const before = shown().value;
      await write(user, shown());
      endAsAReload(() => drawn.done());
      drawn = drawThreads(threadsAt(REMARK_ID), { client: signedInAsReader(newQueryClient()) });
      await opened(REMARK_ID);
      if (box === "edit") await press(user, REMARK_ID, CONTROL_LABELS.edit);
      expect(shown().value).toBe(`${before}${BODY}`);
    } finally {
      drawn.done();
      window.restore();
    }
  });
}

test(`${HOST} · the thread order turns, then turns back · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt(REMARK_ID));
  try {
    await opened(REMARK_ID);
    await write(user, field("foot"));
    const order = () => screen.getByRole("button", { name: /^Thread order: / });
    // The order the control names, which the press turns.
    const named = () =>
      screen.queryByRole("button", { name: "Thread order: Oldest first" }) === null
        ? "newest"
        : "oldest";
    const before = named();
    await user.click(order());
    await waitFor(() => expect(named()).not.toBe(before));
    expect(field("foot").value).toBe(BODY);
    await user.click(order());
    await waitFor(() => expect(named()).toBe(before));
    expect(field("foot").value).toBe(BODY);
  } finally {
    drawn.done();
    window.restore();
  }
});

test(`${HOST} · the reader goes back to the list, then opens the record again · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt(REMARK_ID));
  try {
    await opened(REMARK_ID);
    await write(user, field("foot"));
    drawn.go(threadsAt());
    await waitFor(() => expect(document.querySelector("[data-thread-record]")).toBeNull());
    drawn.go(threadsAt(REMARK_ID));
    await opened(REMARK_ID);
    expect(field("foot").value).toBe(BODY);
  } finally {
    drawn.done();
    window.restore();
  }
});

// The address's focus (R12) names an entry of the record that stays drawn and gives that entry the
// caret (`OpenedRecord`), out of the box the reader typed in: the box stays open with its words,
// and an address that focuses no entry leaves it so.
for (const box of ["foot", "reply"] as const) {
  test(`${HOST} · the address focuses an entry of the record, then none · ${box} · typed`, async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(REMARK_ID));
    // The box at the foot, or the reply box open under the record's root.
    const which = box === "foot" ? "foot" : REMARK_ID;
    const record = () => document.querySelector("[data-thread-record]");
    try {
      await opened(REMARK_ID);
      if (box === "reply") await press(user, REMARK_ID, CONTROL_LABELS.reply);
      await write(user, field(which));
      const first = record();
      const state: EntryFocus = { threadEntry: REPLY_ID };
      // The focus change blurs the typed field. Keep user-event's resulting change in the address
      // action's event scope.
      getConfig().eventWrapper(() => {
        drawn.go(threadsAt(REMARK_ID), { state });
      });
      await waitFor(() => expect(document.activeElement).toBe(entry(REPLY_ID)));
      expect(record(), "the address's focus mounted the record anew").toBe(first);
      expect(boxOf(which), "the address's focus closed the box").toBeDefined();
      expect(field(which).value).toBe(BODY);
      drawn.go(threadsAt(REMARK_ID));
      expect(entry(REPLY_ID), "the reply kept its focus").not.toHaveAttribute("tabindex");
      expect(record(), "an address with no focus mounted the record anew").toBe(first);
      expect(boxOf(which), "an address with no focus closed the box").toBeDefined();
      expect(field(which).value).toBe(BODY);
    } finally {
      drawn.done();
      window.restore();
    }
  });
}

// --- New thread's post box (content NEW-3) ------------------------------------------------------

const NEW_HOST = "Threads New thread";

/** The post box's field, in New thread's box. */
const postField = () =>
  within(boxOf("new") ?? document.body).getByRole<HTMLTextAreaElement>("textbox", {
    name: THREADS_WORDS.post_box,
  });

/** Opens New thread from the list and turns it to a post. */
async function openPost(user: UserEvent): Promise<void> {
  await user.click(await screen.findByRole("button", { name: THREADS_WORDS.new_thread }));
  await user.click(await screen.findByRole("button", { name: THREADS_WORDS.write_post }));
  await waitFor(() => expect(postField()).toBeTruthy());
}

/** Leaves New thread with the caret out of every box, as Escape does (R12). */
async function leaveNewThread(user: UserEvent): Promise<void> {
  act(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
  await user.keyboard("{Escape}");
  await waitFor(() => expect(document.querySelector("[data-new-thread]")).toBeNull());
}

test(`${NEW_HOST} · the reader turns to the message, then to the post again · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt());
  try {
    await openPost(user);
    await write(user, postField());
    await user.click(screen.getByRole("button", { name: THREADS_WORDS.write_message }));
    expect(
      within(boxOf("new") ?? document.body).queryByRole("textbox", { name: THREADS_WORDS.post_box })
    ).toBeNull();
    await user.click(screen.getByRole("button", { name: THREADS_WORDS.write_post }));
    expect(postField().value).toBe(BODY);
  } finally {
    drawn.done();
    window.restore();
  }
});

test(`${NEW_HOST} · New thread leaves, then opens again · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt());
  try {
    await openPost(user);
    await write(user, postField());
    await leaveNewThread(user);
    await openPost(user);
    expect(postField().value).toBe(BODY);
  } finally {
    drawn.done();
    window.restore();
  }
});

test(`${NEW_HOST} · another agent is chosen · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt());
  const agents = spyOn(api, "listAgents").mockResolvedValue([
    plannerAgent(),
    plannerAgent({ roles: [], session_id: "builder-session", title: "Builder" }),
  ]);
  try {
    await openPost(user);
    await write(user, postField());
    const trigger = () =>
      within(document.querySelector<HTMLElement>("[data-new-thread]") ?? document.body).getByRole(
        "button",
        { name: /^Agent \(optional\) / }
      );
    for (const name of [/^Planner\b/, /^Builder\b/]) {
      await user.click(trigger());
      await user.click(await screen.findByRole("option", { name }));
      expect(postField().value).toBe(BODY);
    }
  } finally {
    agents.mockRestore();
    drawn.done();
    window.restore();
  }
});

test(`${NEW_HOST} · a record opens, then New thread again · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt());
  try {
    await openPost(user);
    await write(user, postField());
    drawn.go(threadsAt(REMARK_ID));
    await opened(REMARK_ID);
    expect(document.querySelector("[data-new-thread]")).toBeNull();
    await openPost(user);
    expect(postField().value).toBe(BODY);
  } finally {
    drawn.done();
    window.restore();
  }
});

test(`${NEW_HOST} · the reader discards the post, then New thread again · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt());
  try {
    await openPost(user);
    await write(user, postField());
    // Escape in the field over words the reader wrote asks before it drops them.
    await user.keyboard("{Escape}");
    await user.click(await screen.findByRole("button", { name: "Discard" }));
    await waitFor(() => expect(postField().value).toBe(""));
    await leaveNewThread(user);
    await openPost(user);
    expect(postField().value).toBe("");
  } finally {
    drawn.done();
    window.restore();
  }
});

test(`${NEW_HOST} · the page reloaded, then back · typed`, async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  let drawn = drawThreads(threadsAt());
  try {
    await openPost(user);
    await write(user, postField());
    endAsAReload(() => drawn.done());
    drawn = drawThreads(threadsAt(), { client: signedInAsReader(newQueryClient()) });
    await openPost(user);
    expect(postField().value).toBe(BODY);
  } finally {
    drawn.done();
    window.restore();
  }
});
