import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  type Mock,
  spyOn,
  test,
} from "bun:test";
import type { MessageThreadPage } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { movedMessage } from "../../../__tests__/comment-fixture";
import { newQueryClient, signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { pressAsInputMethod } from "../../../__tests__/input-method-keys";
import { seedChunk, statesOf } from "../../../__tests__/registry-states";
import { plannerAgent } from "../../../__tests__/search-fixture";
import { api } from "../../../api/client";
import type { Agent, CommentWithTrees, Message } from "../../../api/types";
import { agentStatesQuery } from "../../refs/agent-registry";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { CONTROL_LABELS } from "../page-words";
import messageCreatedBody from "./fixtures/message-created.json";
import messagesInBody from "./fixtures/messages-in.json";
import { answerThreads, drawThreads, KEY, stubWindow, threadsAt } from "./threads-view-fixture";

/**
 * The reply boxes of an opened agent thread's record (dispatch://INFRA-5704/spec#b-r-new-thread,
 * R10, R15): the box at the foot and the box under an entry say before the send that a send to a
 * live party that advertises no delivery mode records a failed attempt, as New thread's box says
 * it (`NewThread.test.tsx`), and the send goes as it would without the warning. The record is the
 * reader's message to the planner's role over the server's answers captured at the stack base
 * (`fixtures/README.md`), read as the comment with its id, whose root's one mention is
 * `role:planner`: an agent thread, so every reply in it names that mention. No capture holds the
 * agent registry, so each case puts the registry's answer in the cache before the record opens,
 * as a page that read it earlier holds it, and answers the states read a reply box sends for the
 * party it names with the same rows, with the planner as every picker's test draws it
 * (`__tests__/search-fixture.ts`).
 */

const MESSAGES = (messagesInBody as unknown as MessageThreadPage).threads ?? [];

/** The root of the message thread of All's first page whose words begin with `words`. */
function messageRoot(words: string) {
  const found = MESSAGES.find((row) => row.message.body.startsWith(words));
  if (found === undefined) throw new Error(`No message page of the fixtures holds "${words}".`);
  return found.message;
}

/** The reader's message to the planner's role (`role:planner`), with the planner's replies. */
const ROOT = messageRoot("Can the list show");

/** Dispatch's `201` to a box's send: the comment it stored. */
const CREATED: CommentWithTrees = movedMessage(messageCreatedBody as unknown as Message);

const WORDS = "Under the root.";

/** What a box says of a party that takes no message, in the words New thread's case reads. */
const FAILED_ATTEMPT = /records a failed attempt/i;

const box = (which: string) =>
  document.querySelector<HTMLElement>(`[data-thread-box="${which}"]`) ?? undefined;

/** Waits for the record's box at the foot, then opens the box under its root. */
async function openBoxes(user: UserEvent): Promise<void> {
  await waitFor(() => expect(box("foot")).toBeDefined());
  await user.click(
    within(
      document.querySelector<HTMLElement>(`[data-thread-entry="${ROOT.id}"]`) ?? document.body
    ).getByRole("button", { name: CONTROL_LABELS.reply })
  );
  await waitFor(() => expect(box(ROOT.id)).toBeDefined());
}

let states: Mock<typeof api.listAgentStates>;
beforeEach(() => {
  states = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
});
afterEach(() => {
  states.mockRestore();
});

function seedTarget(client: QueryClient, agents: Agent[]): void {
  seedChunk(client, [ROOT.target ?? ""], agents);
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

describe("the reply boxes of an opened agent thread's record (R10, R15)", () => {
  test("a live party that advertises no delivery mode: each reply box of an opened agent thread's record says that a send to it records a failed attempt, and the send goes as before", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const answered = Promise.withResolvers<CommentWithTrees>();
    const create = spyOn(api, "createComment").mockReturnValue(answered.promise as never);
    // The planner's session is live, listed and holds the thread's role, but its capabilities
    // hold no delivery mode (`deliveryModesOf`), as a session whose plugin cannot reach its
    // conversation advertises.
    const client = signedInAsReader(newQueryClient());
    seedTarget(client, [plannerAgent({ capabilities: [] })]);
    states.mockImplementation(statesOf([plannerAgent({ capabilities: [] })]));
    const drawn = drawThreads(threadsAt(ROOT.id), { client });
    try {
      await openBoxes(user);
      for (const [where, which] of [
        ["at the foot", "foot"],
        ["under the root", ROOT.id],
      ] as const) {
        await waitFor(() =>
          expect(
            box(which)?.textContent ?? "",
            `the box ${where} says nothing of a party that takes no message`
          ).toMatch(FAILED_ATTEMPT)
        );
      }
      await user.type(
        within(box(ROOT.id) as HTMLElement).getByRole("textbox", { name: CONTROL_LABELS.reply }),
        WORDS
      );
      await user.click(
        within(box(ROOT.id) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.send })
      );
      // The reply names the root's one mention beside its words, in the mode a leading slash
      // picks, else Send.
      expect(create.mock.calls.map((call) => call.slice(0, 2)) as unknown[]).toEqual([
        [
          KEY,
          {
            body: WORDS,
            delivery: "steer",
            mentions: [{ target: ROOT.target }],
            reply_to: ROOT.id,
          },
        ],
      ]);
      await act(async () => answered.resolve(CREATED));
      await waitFor(() => expect(box(ROOT.id), "the box stays once sent").toBeUndefined());
    } finally {
      answered.resolve(CREATED);
      create.mockRestore();
      drawn.done();
      window.restore();
    }
  });

  const SILENT: readonly (readonly [string, (client: QueryClient) => Promise<void> | void])[] = [
    [
      "the session that holds the thread's role advertises Send",
      (client) => {
        seedTarget(client, [plannerAgent()]);
        states.mockImplementation(statesOf([plannerAgent()]));
      },
    ],
    [
      "no listed session holds the thread's role, beside a listed session that takes no message",
      (client) => {
        const unheld = [plannerAgent({ capabilities: [], roles: [] })];
        seedTarget(client, unheld);
        states.mockImplementation(statesOf(unheld));
      },
    ],
    ["the registry lists no session", () => undefined],
  ];
  for (const [registry, seed] of SILENT) {
    test(`no reply box of an opened agent thread's record warns where ${registry}`, async () => {
      const window = stubWindow(1440);
      answerThreads();
      const user = userEvent.setup();
      const client = signedInAsReader(newQueryClient());
      await seed(client);
      const drawn = drawThreads(threadsAt(ROOT.id), { client });
      try {
        await openBoxes(user);
        expect(
          document.querySelector("[data-thread-record]")?.textContent ?? "",
          "a box warned of a party that nothing shows takes no message"
        ).not.toMatch(FAILED_ATTEMPT);
      } finally {
        drawn.done();
        window.restore();
      }
    });
  }

  // The box is the shared comment composer, which judges a party by the last party read that
  // answered: a later read that fails keeps those rows, so the warning they give stays, as on
  // every surface the composer is drawn on.
  test("a reply box of an opened agent thread's record keeps the warning of the last answered party read while the registry's reads fail", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const client = signedInAsReader(newQueryClient());
    seedTarget(client, [plannerAgent({ capabilities: [] })]);
    states.mockRejectedValue(new Error("The listener did not answer."));
    await client.prefetchQuery({ ...agentStatesQuery([ROOT.target ?? ""]), staleTime: 0 });
    const drawn = drawThreads(threadsAt(ROOT.id), { client });
    try {
      await openBoxes(user);
      for (const which of ["foot", ROOT.id]) {
        await waitFor(() => expect(box(which)?.textContent ?? "").toMatch(FAILED_ATTEMPT));
      }
      expect(states, "the box read the party's state again").toHaveBeenCalled();
    } finally {
      drawn.done();
      window.restore();
    }
  });
});

// A reader typing Chinese, Japanese or Korean drops a candidate with Escape: that Escape is the
// input method's, marked `isComposing`, or sent unmarked with keyCode 229 after the composition's
// end, as Safari sends it (WebKit bug 165004). In the box under an entry it leaves the box open
// with the caret in it; a plain Escape after it leaves the box, which goes.
test("an input method's Escape in the box under an entry leaves the box open, and a plain Escape leaves it", async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt(ROOT.id));
  try {
    await openBoxes(user);
    const field = within(box(ROOT.id) as HTMLElement).getByRole("textbox", {
      name: CONTROL_LABELS.reply,
    });
    expect(field, "the box under the root takes no caret").toHaveFocus();
    expect(
      pressAsInputMethod(field, "Escape", {
        beforePlain: () => {
          expect(box(ROOT.id), "an input method's Escape closed the box").toBeDefined();
          expect(field, "an input method's Escape took the caret out of the box").toHaveFocus();
        },
      })
    ).toEqual({ composing: true, plain: false, safari: true });
    expect(box(ROOT.id), "a plain Escape left the box open").toBeUndefined();
  } finally {
    drawn.done();
    window.restore();
  }
});
