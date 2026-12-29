import { describe, expect, test } from "bun:test";
import { IDEMPOTENCY_KEY_COMMITTED } from "@legion/contracts";
import { commandOf } from "../../test/direct-reply-stand-in";
import type { DeliveryReplyArgs, DispatchDelivery } from "../delivery";
import {
  DispatchNoRouteError,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "../dispatch-http";
import { lostAnswerNotice, lostAnswers, unstoredAnswerNotice } from "../lost-answer";

const POST = "5b1f0c7e-2d3a-4c4b-9e5f-6a7b8c9d0e1f";
const QUESTION = "What blocks the release?";
const ANSWER = "The migration guard.\nIt waits for the second replica.";
const SEND = `dispatch comment --body ... --reply-to ${POST}`;
const SEND_ANSWER = `dispatch comment --body '${ANSWER}' --reply-to ${POST}`;
const READ = `dispatch read --comment ${POST}`;
const MESSAGE_SEND = `dispatch message --body '${ANSWER}' --in-reply-to ${POST}`;
const MESSAGE_READ = `dispatch read --message ${POST}`;

const LANDED = new DispatchWriteLandedError(IDEMPOTENCY_KEY_COMMITTED, 409, "POST", "/reply");
const UNAVAILABLE = new DispatchServiceError("UNAVAILABLE", 503, "starting");
const RUNNING = new DispatchWriteUnsettledError(UNAVAILABLE, 3, "key", undefined, { told: true });
const UNSETTLED = new DispatchWriteUnsettledError(UNAVAILABLE, 4, "key");

function post(fields: Partial<DispatchDelivery> = {}): DispatchDelivery {
  return {
    resource: "comment",
    id: POST,
    attempt: 1,
    mode: "btw",
    replyFields: { target: "session:ses_reader" },
    issueKey: null,
    body: QUESTION,
    direct: true,
    ...fields,
  };
}

const { direct: _direct, ...mention } = post();
const message = (fields: Partial<DispatchDelivery> = {}): DispatchDelivery => ({
  ...mention,
  resource: "message",
  replyFields: {},
  ...fields,
});

const command = (body = "/model opus") => post({ mode: "steer", body });

describe("lostAnswerNotice", () => {
  // If this test fails because it is brittle, delete it.
  test("a side question's answer that was not stored comes with its question and the command that holds its whole text", () => {
    expect(lostAnswerNotice(post(), { body: ANSWER }, new DispatchNoRouteError())).toBe(
      [
        `Dispatch did not store your answer to this side question (comment ${POST}): ${QUESTION}`,
        `To send it again: ${SEND_ANSWER}`,
      ].join("\n")
    );
  });

  // If this test fails because it is brittle, delete it.
  test("a command's outcome that was not stored comes with the command that was run and the one that sends the outcome", () => {
    expect(
      lostAnswerNotice(
        command(),
        { body: "Model set to opus.", command_outcome: "ran" },
        new DispatchNoRouteError()
      )
    ).toBe(
      [
        `Dispatch did not store the outcome of this command (comment ${POST}): /model opus`,
        `To send it again: dispatch comment --body 'Model set to opus.' --reply-to ${POST}`,
      ].join("\n")
    );
  });

  // If this test fails because it is brittle, delete it.
  test("a side question that got no answer comes with the reason", () => {
    expect(lostAnswerNotice(post(), { error: "no model" }, new DispatchNoRouteError())).toBe(
      [
        `Dispatch did not store why this side question got no answer (comment ${POST}): ${QUESTION}`,
        "The reason was:",
        "```",
        "no model",
        "```",
        `To answer the question: ${SEND}`,
      ].join("\n")
    );
  });

  for (const [name, error] of [
    ["a landed write", LANDED],
    ["a write that still runs", RUNNING],
    ["an unsettled write", UNSETTLED],
    ["a 5xx", UNAVAILABLE],
  ] as const) {
    // If this test fails because it is brittle, delete it.
    test(`${name} may be stored, so the notice says to read the conversation first`, () => {
      expect(lostAnswerNotice(post(), { body: ANSWER }, error)).toBe(
        [
          `Dispatch may have stored your answer to this side question (comment ${POST}): ${QUESTION}`,
          `Read the conversation first: ${READ}`,
          `If it is not there, send it again: ${SEND_ANSWER}`,
        ].join("\n")
      );
    });
  }

  for (const [name, fields, error, ends] of [
    [
      "a person's message",
      {},
      new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "no such message"),
      ["not", [`To send it again: ${MESSAGE_SEND}`]],
    ],
    [
      "a broadcast's copy",
      { broadcastId: "b1" },
      UNSETTLED,
      [
        "may",
        [
          `Read the conversation first: ${MESSAGE_READ}`,
          `If it is not there, send it again: ${MESSAGE_SEND}`,
        ],
      ],
    ],
  ] as const) {
    // If this test fails because it is brittle, delete it.
    test(`${name} is named as a message, with a message's commands`, () => {
      const [stored, commands] = ends;
      expect(lostAnswerNotice(message(fields), { body: ANSWER }, error)).toBe(
        [
          `Dispatch ${stored === "not" ? "did not store" : "may have stored"} your answer to this side question (message ${POST}): ${QUESTION}`,
          ...commands,
        ].join("\n")
      );
    });
  }

  test("the question is cut at 200 characters and the answer is not", () => {
    const long = "a".repeat(300);
    const notice = lostAnswerNotice(post({ body: long }), { body: long }, new Error("refused"));

    expect(notice?.split("\n")).toEqual([
      expect.stringMatching(/: a{200}…$/),
      `To send it again: dispatch comment --body ${long} --reply-to ${POST}`,
    ]);
  });

  test.each([
    ["quotes, a dollar sign, a backtick and line feeds", `It's "$HOME" or \`id\`:\n\\n $(id)!\n`],
    ["a flag at its start", "--force is the flag.\nUse it once."],
  ])("a shell gives dispatch the whole text of an answer with %s", (_, answer) => {
    const notice = lostAnswerNotice(post(), { body: answer }, new DispatchNoRouteError());

    expect(commandOf(notice ?? "")).toEqual([
      "comment",
      ...(answer.startsWith("--") ? [`--body=${answer}`] : ["--body", answer]),
      "--reply-to",
      POST,
    ]);
  });

  describe("at the longest command that Linux starts", () => {
    const room = 131_071 - `dispatch comment --body '' --reply-to ${POST}`.length;
    const longest = "é".repeat(room / 2).padEnd(Math.ceil(room / 2), "a");

    test("the command holds the text", () => {
      const notice = lostAnswerNotice(post(), { body: longest }, new DispatchNoRouteError());
      const command = `dispatch comment --body '${longest}' --reply-to ${POST}`;

      expect(notice).toEndWith(`${QUESTION}\nTo send it again: ${command}`);
      expect(Bun.spawnSync(["bash", "-n", "-c", command]).exitCode).toBe(0);
    });

    test("one byte more leaves the text beside the command", () => {
      const text = `${longest}a`;
      const notice = lostAnswerNotice(post(), { body: text }, new DispatchNoRouteError());

      expect(notice).toEndWith(
        `${QUESTION}\nYour answer was:\n\`\`\`\n${text}\n\`\`\`\nTo send it again: ${SEND}`
      );
    });
  });

  test("a reason that holds a fence stays whole inside a longer one", () => {
    const reason = "The model said:\n````sh\ndispatch read\n````\nThen it stopped.";
    const notice = lostAnswerNotice(post(), { error: reason }, new DispatchNoRouteError());

    expect(notice).toEndWith(
      `\nThe reason was:\n\`\`\`\`\`\n${reason}\n\`\`\`\`\`\nTo answer the question: ${SEND}`
    );
  });

  test("a broker outage stored nothing, and the notice says so", () => {
    const outage = new DispatchServiceError("BROKER_UNAVAILABLE", 503, "no token was checked");
    const notice = lostAnswerNotice(post(), { body: ANSWER }, outage);

    expect(notice).toStartWith("Dispatch did not store your answer");
    expect(notice).toEndWith(`\nTo send it again: ${SEND_ANSWER}`);
  });

  const silent: readonly (readonly [string, DispatchDelivery, DeliveryReplyArgs, unknown])[] = [
    ["a mention on an issue", { ...mention, issueKey: "CORE-1" }, { body: ANSWER }, LANDED],
    ["a message on an issue", message({ issueKey: "CORE-1" }), { body: ANSWER }, LANDED],
    ["a post that is no command", command("ship it"), { body: "not run" }, new Error("refused")],
    ["a refused post", command(), { error: "not sent" }, new Error("refused")],
    ["a reason that landed", post(), { error: "no model" }, LANDED],
  ];
  for (const [name, delivery, result, error] of silent) {
    test(`${name} brings no notice`, () => {
      expect(lostAnswerNotice(delivery, result, error)).toBeUndefined();
    });
  }
});

describe("unstoredAnswerNotice", () => {
  test.each([
    [
      "a mention on an issue",
      { ...mention, issueKey: "CORE-1" },
      `dispatch comment --issue CORE-1 --body '${ANSWER}' --reply-to ${POST}`,
    ],
    [
      "a message on an issue",
      message({ issueKey: "CORE-1" }),
      `dispatch message --issue CORE-1 --body '${ANSWER}' --in-reply-to ${POST}`,
    ],
    ["a message", message(), MESSAGE_SEND],
    ["a direct post", post(), SEND_ANSWER],
  ] as const)("the notice for %s names how to answer it", (_, delivery, send) => {
    const notice = unstoredAnswerNotice(delivery, { body: ANSWER }, new DispatchNoRouteError());

    expect(notice).toEndWith(`\nTo send it again: ${send}`);
  });

  test("the notice for a comment on a document, which no command answers, holds the text apart", () => {
    const notice = unstoredAnswerNotice(mention, { body: ANSWER }, new DispatchNoRouteError());

    expect(notice).toEndWith(
      `${QUESTION}\nYour answer was:\n\`\`\`\n${ANSWER}\n\`\`\`\nTo send it again: reply in the thread of that comment`
    );
  });

  test("the word that a shell command's outcome is not known is an outcome", () => {
    const unknown = { body: "The result is unknown." };

    expect(unstoredAnswerNotice(command("!touch ran"), unknown, new Error("no"))).toStartWith(
      "Dispatch did not store the outcome of this command"
    );
  });
});

describe("lostAnswers", () => {
  test("a post whose answer and whose error reply are both lost brings the answer's notice alone", async () => {
    const shown: { readonly notice: string; readonly session: string }[] = [];
    const lost = lostAnswers((notice, session) => shown.push({ notice, session }));
    const delivery = post();
    const refused = new Error("refused");
    const outcomes: unknown[] = [];

    for (const result of [{ body: ANSWER }, { error: "refused" }]) {
      await lost
        .watch(delivery, result, "ses_reader", Promise.reject(refused))
        .catch((error: unknown) => outcomes.push(error));
    }
    await lost.watch(post(), { body: ANSWER }, "ses_reader", Promise.resolve());

    expect(outcomes).toEqual([refused, refused]);
    expect(shown).toEqual([{ notice: expect.stringContaining(ANSWER), session: "ses_reader" }]);
  });
});
