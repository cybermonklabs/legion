import { describe, expect, test } from "bun:test";
import type { CreateCommentInput, CreateMessageInput } from "./dispatch-api";
import { underMessage, writeUnder } from "./dispatch-api-under";

const MESSAGE = "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c";

function recordingWriter() {
  const sent: Array<
    | { readonly route: "comment"; readonly issue: string; readonly input: CreateCommentInput }
    | { readonly route: "message"; readonly issue: string; readonly input: CreateMessageInput }
  > = [];
  return {
    sent,
    writer: {
      comment: async (issue: string, input: CreateCommentInput) => {
        sent.push({ route: "comment", issue, input });
        return { id: "comment-1" };
      },
      message: async (issue: string, input: CreateMessageInput) => {
        sent.push({ route: "message", issue, input });
        return { id: "message-2" };
      },
    },
  };
}

describe("underMessage names a message of an issue, and nothing else", () => {
  test("a message address, with or without one of its blocks", () => {
    expect(underMessage(`dispatch://DSP-1/message/${MESSAGE}`)).toEqual({
      issue: "DSP-1",
      id: MESSAGE,
    });
    expect(underMessage(`dispatch://DSP-1/message/${MESSAGE.toUpperCase()}#b-q%3A1`)).toEqual({
      issue: "DSP-1",
      id: MESSAGE,
      block: "q:1",
    });
  });

  test("every other address", () => {
    for (const under of [
      "dispatch://DSP-1",
      `dispatch://DSP-1/ask/${MESSAGE}`,
      `dispatch://DSP-1/comment/${MESSAGE}`,
      `dispatch://lens/${MESSAGE}`,
      "dispatch://DSP-1/message/not-a-uuid",
      `dispatch://DSP-1/message/${MESSAGE}/more`,
      `dispatch://DSP-1/message/${MESSAGE}#b-`,
      `https://dispatch.example/issues/DSP-1/messages/${MESSAGE}`,
    ]) {
      expect(underMessage(under), under).toBeUndefined();
    }
  });
});

describe("writeUnder writes under any node of an issue without its caller naming the kind", () => {
  for (const under of [
    "dispatch://DSP-1",
    `dispatch://DSP-1/ask/${MESSAGE}`,
    `dispatch://DSP-1/comment/${MESSAGE}`,
  ]) {
    test(`a comment carries under ${under}`, async () => {
      const { sent, writer } = recordingWriter();
      const written = await writeUnder(writer, "DSP-1", under, "On it.");
      expect(written).toEqual({ kind: "comment", comment: { id: "comment-1" } });
      expect(sent).toEqual([
        { route: "comment", issue: "DSP-1", input: { body: "On it.", under } },
      ]);
    });
  }

  test("under a message, the reply goes to the issue's messages with in_reply_to", async () => {
    const { sent, writer } = recordingWriter();
    const written = await writeUnder(
      writer,
      "DSP-1",
      `dispatch://DSP-1/message/${MESSAGE}`,
      "On it."
    );
    expect(written).toEqual({ kind: "message", message: { id: "message-2" }, inReplyTo: MESSAGE });
    expect(sent).toEqual([
      { route: "message", issue: "DSP-1", input: { body: "On it.", in_reply_to: MESSAGE } },
    ]);
  });

  test("under a block of a message, the reply names that block", async () => {
    const { sent, writer } = recordingWriter();
    await writeUnder(writer, "DSP-1", `dispatch://DSP-1/message/${MESSAGE}#b-b2`, "On two.");
    expect(sent).toEqual([
      {
        route: "message",
        issue: "DSP-1",
        input: { body: "On two.", in_reply_to: MESSAGE, in_reply_to_block: "b2" },
      },
    ]);
  });
});
