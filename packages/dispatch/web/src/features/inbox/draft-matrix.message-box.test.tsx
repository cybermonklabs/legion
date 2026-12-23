import { beforeAll, expect, spyOn, test } from "bun:test";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import {
  BODY,
  drawInboxColumn,
  HELD,
  holdInInboxBox,
  inboxBoxField,
  inboxNote,
  inboxPane,
  newQueryClient,
  REFUSAL,
  signedInAsReader,
} from "../../__tests__/draft-matrix-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { api } from "../../api/client";
import type {
  IssueDetails,
  Message,
  MessageRead,
  MyReplyRow,
  MyReplyThreadRow,
} from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installInboxApiMocks } from "./inbox-fixture";
import { threadSendKey } from "./ThreadBody";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const HOST = "Inbox message box";

const bob = { id: "bob", kind: "user" } as const;

function issueMessage(id: string, issueKey: string): Message {
  return {
    author: bob,
    body: "Can someone look at the build?",
    broadcast_id: null,
    created_at: "2026-10-12T00:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: issueKey,
    reply_block: null,
    target: null,
  };
}

const conversations: Record<string, MessageRead[]> = {
  "CORE-1": [{ message: issueMessage("message-1", "CORE-1"), replies: [] }],
  "CORE-2": [{ message: issueMessage("message-9", "CORE-2"), replies: [] }],
};

function messageRow(overrides: Partial<MyReplyThreadRow>): MyReplyThreadRow {
  return {
    issue: { key: "CORE-1", title: "Fix the thing" },
    kind: "message",
    read_through: "2026-10-12T00:30:00Z",
    ref: "/issues/CORE-1?message=message-1",
    reply: {
      author: bob,
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Can someone look at the build?",
      id: "message-1",
      kind: "reply",
    },
    subject: "The build",
    thread_id: "message-1",
    unread: false,
    unread_count: 0,
    version: 1,
    priority_from: null,
    resolved_priority: null,
    ...overrides,
  };
}

const firstRow = messageRow({});
const otherRow = messageRow({
  issue: { key: "CORE-2", title: "Other issue" },
  ref: "/issues/CORE-2?message=message-9",
  thread_id: "message-9",
});

const messageReply = sentRequest(BODY, {
  actor: bob,
  excerpt: "",
  id: "message-1",
  parentKind: "message",
});

interface Column {
  readonly move: (row: MyReplyRow) => void;
  readonly reload: (row: MyReplyRow) => void;
  readonly restore: () => void;
  readonly user: UserEvent;
}

async function openColumn(row: MyReplyRow, stopped: boolean): Promise<Column> {
  const user = userEvent.setup();
  const client = signedInAsReader(newQueryClient());
  const reads = [
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    spyOn(api, "listIssueMessages").mockImplementation(
      async (issueKey) => conversations[issueKey] ?? []
    ),
    spyOn(api, "listAgents").mockResolvedValue([]),
  ];
  const createComment = spyOn(api, "createComment");
  const createMessage = spyOn(api, "createMessage");
  if (stopped) {
    await stopSend(client, threadSendKey("message-1"), messageReply, [
      createComment,
      createMessage,
    ]);
  }
  createComment.mockRejectedValue(REFUSAL);
  createMessage.mockRejectedValue(REFUSAL);
  const column = drawInboxColumn(client, row, () => signedInAsReader(newQueryClient()));
  return {
    move: column.move,
    reload: column.reload,
    restore: () => {
      column.unmount();
      createComment.mockRestore();
      createMessage.mockRestore();
      for (const read of reads) read.mockRestore();
    },
    user,
  };
}

for (const held of HELD) {
  test(`${HOST} · the column moves to another row, then back · ${held}`, async () => {
    const column = await openColumn(firstRow, held === "stopped");
    try {
      await holdInInboxBox(column.user, held);
      column.move(otherRow);
      const other = await waitFor(() => {
        const box = inboxPane().querySelector('[data-inbox-thread="message-9"]');
        if (box === null) throw new Error("expected the other thread");
        return inboxBoxField().value;
      });
      column.move(firstRow);
      await waitFor(() =>
        expect(inboxPane().querySelector('[data-inbox-thread="message-1"]')).not.toBe(null)
      );
      expect({ back: { note: inboxNote(), text: inboxBoxField().value }, other }).toEqual({
        back: { note: held === "typed" ? "none" : held, text: BODY },
        other: "",
      });
    } finally {
      column.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · Escape in the field · ${held}`, async () => {
    const column = await openColumn(firstRow, held === "stopped");
    try {
      await holdInInboxBox(column.user, held);
      await column.user.click(inboxBoxField());
      await column.user.keyboard("{Escape}");
      expect({ note: inboxNote(), text: inboxBoxField().value }).toEqual({
        note: held === "typed" ? "none" : held,
        text: BODY,
      });
    } finally {
      column.restore();
    }
  });
}

test(`${HOST} · Cancel reply · cannot make: a standing box draws no Cancel reply`, async () => {
  const column = await openColumn(firstRow, false);
  try {
    await holdInInboxBox(column.user, "typed");
    expect(within(inboxPane()).queryAllByRole("button", { name: "Cancel reply" }).length).toBe(0);
  } finally {
    column.restore();
  }
});

test(`${HOST} · Close, then Discard draft? · cannot make: the box draws no Close`, async () => {
  const column = await openColumn(firstRow, false);
  try {
    await holdInInboxBox(column.user, "typed");
    expect(within(inboxPane()).queryAllByRole("button", { name: "Close" }).length).toBe(0);
  } finally {
    column.restore();
  }
});

for (const held of HELD) {
  test(`${HOST} · the page reloaded, then back · ${held}`, async () => {
    const column = await openColumn(firstRow, held === "stopped");
    try {
      await holdInInboxBox(column.user, held);
      column.reload(firstRow);
      const field = await within(
        await screen.findByTestId("inbox-pane")
      ).findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
      expect({ note: inboxNote(), text: field.value }).toEqual({
        note: held === "typed" ? "none" : held,
        text: BODY,
      });
    } finally {
      column.restore();
    }
  });
}
