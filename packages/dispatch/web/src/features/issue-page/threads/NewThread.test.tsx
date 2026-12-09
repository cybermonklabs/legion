import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import type { IssueCollaboratorAgent } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";

import { REFUSAL } from "../../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../../__tests__/network";
import { issueCollaborators, plannerAgent } from "../../../__tests__/search-fixture";
import { api } from "../../../api/client";
import type { Agent } from "../../../api/types";
import { agentsQuery } from "../../refs/agent-registry";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { draftParties } from "../../refs/party-references";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import agentsBody from "./fixtures/agents-registry.json";
import commentHeadBody from "./fixtures/comment-head.json";
import messageCreatedBody from "./fixtures/message-created.json";
import { answerThreads, drawThreads, KEY, stubWindow, threadsAt } from "./threads-view-fixture";

/**
 * New thread (dispatch://INFRA-6935, spec R4 and content section 11;
 * dispatch://INFRA-5704/spec#b-r-new-thread, R10, R11, R15) in each of its states. The reads of
 * Threads and Dispatch's `201`s are the server's answers captured at the stack base, and the agent
 * registry is the first slice's capture of production's (`fixtures/README.md`,
 * `agents-registry.json`): 40 sessions, most holding one Legion role, some holding none, two with
 * no title. No capture holds the issue's collaborators, so that read is answered as every picker's
 * test answers it (`__tests__/search-fixture.ts`): one session of the registry that wrote in the
 * issue, and the issue's reviewer role, which no live session holds.
 */

/** The captured registry, each session as `GET /api/v1/agents` lists it. */
const REGISTRY: readonly Agent[] = agentsBody.map((entry) => plannerAgent(entry));

function listed(title: string): Agent {
  const agent = REGISTRY.find((one) => one.title === title);
  if (agent === undefined) throw new Error(`The registry capture lists no "${title}".`);
  return agent;
}

/** A session that holds a Legion role, one that holds none, and the one that wrote in the issue. */
const ROLE_HOLDER = listed("Legion reviewer · ACME-1");
const ROLE_TARGET = "role:legion-acme-acme-1-reviewer";
const NO_ROLE = listed("agent-1");
const NO_ROLE_TARGET = `session:${NO_ROLE.session_id}`;
const WRITER = listed("agent-4");
const WRITER_TARGET = `session:${WRITER.session_id}`;

/** The issue's reviewer role as the collaborators record it: no live session holds it now. */
const REVIEWER_TOKEN = "legion-p-core-1-reviewer";
const STOPPED_TARGET = `role:${REVIEWER_TOKEN}`;
const REVIEWER: IssueCollaboratorAgent = {
  kind: "session",
  last_at: null,
  legion: {
    replaced_at: null,
    replaced_by: null,
    role: "reviewer",
    role_token: REVIEWER_TOKEN,
    started_at: "2026-11-26T11:00:00Z",
  },
  reasons: ["claimed"],
  session_id: "reviewer-session",
  title: "Reviewer",
};

/** The registry's session that wrote in the issue, as the collaborators record it. */
const WROTE: IssueCollaboratorAgent = {
  kind: "session",
  last_at: "2026-11-26T11:30:00Z",
  legion: null,
  reasons: ["posted"],
  session_id: WRITER.session_id,
  title: WRITER.title,
};

/** Each registry session's one address: the role it holds, else its session. */
const EXPECTED_TARGETS = [
  ...REGISTRY.map((agent) =>
    agent.roles?.[0] === undefined ? `session:${agent.session_id}` : `role:${agent.roles[0]}`
  ),
  STOPPED_TARGET,
];

/** Dispatch's `201` to a message's send, and to a post's (the captured comment). */
const CREATED = messageCreatedBody;
const POSTED = commentHeadBody.comment;

const WORDS = "Start the copies after the checks.";

const panel = () => document.querySelector<HTMLElement>("[data-new-thread]") ?? undefined;
const inPanel = () => within(panel() ?? document.body);
const box = () => document.querySelector<HTMLElement>('[data-thread-box="new"]') ?? document.body;
/** The chooser's trigger, named by its label and then by what it shows. */
const trigger = () =>
  inPanel().getByRole("button", {
    name: new RegExp(`^${THREADS_WORDS.chooser}( \\(optional\\))? `),
  });
const filterBox = () =>
  screen.getByRole<HTMLInputElement>("combobox", { name: THREADS_WORDS.chooser_filter });
/** The chooser's open list, portalled to the body; null while it is shut. */
const chooser = () => screen.queryByRole("listbox", { name: `${THREADS_WORDS.chooser} options` });
const messageField = () =>
  within(box()).getByRole<HTMLTextAreaElement>("textbox", { name: THREADS_WORDS.message_box });
const postField = () =>
  within(box()).getByRole<HTMLTextAreaElement>("textbox", { name: THREADS_WORDS.post_box });
const sendButton = () =>
  within(box()).getByRole("button", {
    name: new RegExp(`^(${CONTROL_LABELS.send}|${ANSWER_LINES.sending})$`),
  });
/** "To ‹agent›", the first part of the send's line in message mode (content BOX-5). */
const toLine = () => sendButton().parentElement?.firstElementChild?.textContent;

/** The address an option chooses, which its id ends with (`MultiSelect`'s `optionId`). */
function targetOf(option: Element): string {
  const at = option.id.lastIndexOf("-option-");
  return decodeURIComponent(option.id.slice(at + "-option-".length));
}

/** The options the open list offers, in its order; none while it is shut. */
function offered(): HTMLElement[] {
  const list = chooser();
  return list === null ? [] : within(list).queryAllByRole("option");
}

const option = (target: string) => offered().find((one) => targetOf(one) === target);

/** The addresses the open list offers, in its order. */
function targetsOffered(): string[] {
  return offered().map(targetOf);
}

/** The address of each option marked chosen. */
function chosenTargets(): string[] {
  return offered()
    .filter((one) => one.getAttribute("aria-selected") === "true")
    .map(targetOf);
}

/** The option the arrows mark, which the filter names as its active descendant. */
function marked(): string | null {
  const id = filterBox().getAttribute("aria-activedescendant");
  const shown = id === null ? null : document.getElementById(id);
  return shown === null ? null : targetOf(shown);
}

/** Opens the chooser's list where it is shut, and waits for its options. */
async function openList(user: UserEvent): Promise<void> {
  if (chooser() === null) await user.click(trigger());
  await waitFor(() => expect(offered().length).toBeGreaterThan(0));
}

/** Chooses `target` by a press on its option, opening the list where it is shut. */
async function choose(user: UserEvent, target: string): Promise<void> {
  await openList(user);
  await user.click(option(target) as HTMLElement);
}

/**
 * Threads at 1440 px, with every read answered: Threads' own with the captured answers, the issue's
 * collaborators with `collaborators`, and the registry with `registry`. `reads` holds the path of
 * each read under `/api/` the page sends once `record()` is called, whichever handler answers it.
 */
function drawWithAgents(
  registry: readonly Agent[] = REGISTRY,
  collaborators: readonly IssueCollaboratorAgent[] = [WROTE, REVIEWER]
) {
  const window = stubWindow(1440);
  const sent = answerThreads();
  const asked = { collaborators: 0 };
  answerRequests(
    http.get("/api/v1/issues/:key/collaborators", () => {
      asked.collaborators += 1;
      return Response.json(issueCollaborators({ agents: [...collaborators], issue_key: KEY }));
    })
  );
  const reads: string[] = [];
  let recording = false;
  // Answered last, so it runs first: it notes the read and answers nothing, and the read goes on
  // to the handler that answers it.
  answerRequests(
    http.get("/api/v1/*", ({ request }) => {
      if (recording) reads.push(new URL(request.url).pathname);
    })
  );
  const drawn = drawThreads(threadsAt());
  const agents = spyOn(api, "listAgents").mockResolvedValue([...registry]);
  return {
    agents,
    asked,
    drawn,
    reads,
    sent,
    record(): void {
      recording = true;
    },
    done(): void {
      agents.mockRestore();
      drawn.done();
      window.restore();
    },
  };
}

/** Reads the registry again, as the shell's poller does every 15 s while New thread is open. */
async function readRegistryAgain(client: QueryClient): Promise<void> {
  await act(async () => {
    await client.refetchQueries({ queryKey: agentsQuery().queryKey });
  });
}

/** Waits for All's rows, then opens New thread and waits for its chooser's options. */
async function openNewThread(user: UserEvent): Promise<void> {
  await waitFor(() => expect(document.querySelector("[data-thread-row]")).toBeTruthy());
  await user.click(screen.getByRole("button", { name: THREADS_WORDS.new_thread }));
  await waitFor(() => expect(offered().length).toBeGreaterThan(0));
}

/** Turns New thread to a post (content NEW-3). */
async function toPost(user: UserEvent): Promise<void> {
  await user.click(inPanel().getByRole("button", { name: THREADS_WORDS.write_post }));
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

describe("New thread's chooser (spec R4, content NEW-4 to NEW-15)", () => {
  test("New thread opens with the caret in the chooser's filter, and reads only the registry and the issue's agents, once it opens", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(document.querySelector("[data-thread-row]")).toBeTruthy());
      expect(
        at.agents,
        "the chooser read the registry before New thread opened"
      ).not.toHaveBeenCalled();
      expect(at.asked.collaborators, "the chooser read the collaborators before it opened").toBe(0);
      const before = { ...at.sent };
      at.record();
      await user.click(screen.getByRole("button", { name: THREADS_WORDS.new_thread }));
      await waitFor(() =>
        expect(filterBox(), "New thread put no caret in the filter").toHaveFocus()
      );
      expect(filterBox()).toHaveAttribute("placeholder", THREADS_WORDS.chooser_filter);
      expect(filterBox()).toHaveAttribute("data-control", "search-box");
      expect(trigger()).toHaveAccessibleName(
        `${THREADS_WORDS.chooser} ${THREADS_WORDS.choose_agent}`
      );
      expect(trigger()).toHaveAttribute("aria-expanded", "true");
      expect(filterBox()).toHaveAttribute("aria-controls", chooser()?.id);
      await waitFor(() => expect(offered().length).toBeGreaterThan(0));
      expect(at.agents).toHaveBeenCalledTimes(1);
      expect(at.reads, "New thread read what the @ picker does not").toEqual([
        `/api/v1/issues/${KEY}/collaborators`,
      ]);
      expect(at.sent, "New thread read a page of the list again").toEqual(before);
    } finally {
      at.done();
    }
  });

  test("the captured registry is one option per agent: the issue's own agents first, then every other agent by name, each with the card's avatar and its state", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      const targets = targetsOffered();
      expect(targets, "an agent is offered twice").toHaveLength(new Set(targets).size);
      expect([...targets].sort()).toEqual([...EXPECTED_TARGETS].sort());
      // The issue's own: the session that wrote in it, then its role no live session holds.
      expect(targets.slice(0, 2)).toEqual([WRITER_TARGET, STOPPED_TARGET]);
      const names = offered()
        .slice(2)
        .map((one) => (one.getAttribute("aria-label") ?? "").replace(/, [^,]+$/, ""));
      for (const [index, name] of names.entries()) {
        const next = names[index + 1];
        if (next !== undefined)
          expect(name.localeCompare(next), `${name} before ${next}`).toBeLessThanOrEqual(0);
      }
      expect(option(ROLE_TARGET)).toHaveAccessibleName(`${ROLE_HOLDER.title}, Running`);
      expect(option(STOPPED_TARGET)).toHaveAccessibleName("Reviewer, Not running");
      for (const one of offered()) {
        expect(
          one.querySelector("[data-ask-avatar]"),
          `${one.getAttribute("aria-label")} draws no avatar`
        ).not.toBeNull();
      }
      expect(chosenTargets(), "an option is chosen before a pick").toEqual([]);
    } finally {
      at.done();
    }
  });

  test("the registry read again with new last_seen times, a renamed session, a session gone and one come, moves no option and keeps the marked option marked", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      expect(option(WRITER_TARGET)?.querySelector("[data-ask-avatar]")).toHaveTextContent("A");
      await user.keyboard("{ArrowDown}{ArrowDown}{ArrowDown}");
      const before = targetsOffered();
      const active = marked();
      expect(active, "the arrows marked no option").not.toBeNull();
      // Every session seen again, in the reverse order of the first read, the session with no
      // role gone, and a new one listed.
      const newcomer = plannerAgent({ roles: [], session_id: "newcomer", title: "Aardvark" });
      const now = Date.now();
      at.agents.mockResolvedValue([
        ...REGISTRY.filter((agent) => agent !== NO_ROLE).map((agent, index) => ({
          ...agent,
          last_seen: now + index * 1_000,
          title: agent === WRITER ? "Renamed writer" : agent.title,
        })),
        newcomer,
      ]);
      await readRegistryAgain(at.drawn.client);
      await waitFor(() => expect(option("session:newcomer")).toBeDefined());
      expect(option(WRITER_TARGET)).toHaveAccessibleName("Renamed writer, Running");
      expect(option(WRITER_TARGET)?.querySelector("[data-ask-avatar]")).toHaveTextContent("RW");
      expect(at.agents).toHaveBeenCalledTimes(2);
      expect(targetsOffered(), "an option moved").toEqual([...before, "session:newcomer"]);
      expect(option(NO_ROLE_TARGET), "the session gone is not running").toHaveAccessibleName(
        `${NO_ROLE.title}, Not running`
      );
      expect(marked(), "the marked option is no longer marked").toBe(active);
    } finally {
      at.done();
    }
  });

  test("from the filter ArrowDown walks the options and Enter chooses: that option alone is selected, the caret goes to the box, and the box names the agent", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      const first = targetsOffered()[0] ?? null;
      expect(marked(), "the filter marks the first option").toBe(first);
      await user.keyboard("{ArrowDown}");
      expect(marked()).toBe(targetsOffered()[1] ?? null);
      await user.keyboard("{ArrowUp}");
      expect(marked()).toBe(first);
      await user.type(filterBox(), "reviewer · ACME-1");
      expect(targetsOffered()).toEqual([ROLE_TARGET]);
      await user.keyboard("{ArrowDown}{Enter}");
      expect(chooser(), "the choice left the list open").toBeNull();
      expect(trigger()).toHaveAccessibleName(`${THREADS_WORDS.chooser} ${ROLE_HOLDER.title}`);
      await waitFor(() =>
        expect(messageField(), "the pick left the caret out of the box").toHaveFocus()
      );
      expect(box().textContent).toContain(`${THREADS_WORDS.box.to} ${ROLE_HOLDER.title}`);
      await openList(user);
      expect(chosenTargets()).toEqual([ROLE_TARGET]);
      expect(option(ROLE_TARGET)?.textContent, "the chosen option carries no mark").toContain("✓");
    } finally {
      at.done();
    }
  });

  test("a press on an option chooses it, and a press on another moves the choice", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      await choose(user, NO_ROLE_TARGET);
      expect(chooser(), "the press left the list open").toBeNull();
      expect(trigger()).toHaveAccessibleName(`${THREADS_WORDS.chooser} ${NO_ROLE.title}`);
      await waitFor(() => expect(messageField()).toHaveFocus());
      await choose(user, STOPPED_TARGET);
      expect(trigger()).toHaveAccessibleName(`${THREADS_WORDS.chooser} Reviewer`);
      await openList(user);
      expect(chosenTargets()).toEqual([STOPPED_TARGET]);
      expect(option(STOPPED_TARGET)?.textContent).toContain("✓");
      expect(option(NO_ROLE_TARGET)?.textContent).not.toContain("✓");
    } finally {
      at.done();
    }
  });

  test("one Tab from the filter reaches the box, in message mode and in post mode", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      await waitFor(() => expect(filterBox()).toHaveFocus());
      await user.tab();
      expect(messageField(), "Tab from the filter stopped short of the box").toHaveFocus();
      expect(chooser(), "Tab left the list open").toBeNull();
      await toPost(user);
      await openList(user);
      await waitFor(() => expect(filterBox()).toHaveFocus());
      await user.tab();
      expect(postField(), "Tab from the filter stopped short of the post's box").toHaveFocus();
    } finally {
      at.done();
    }
  });

  test("the filter keeps the agents whose name holds its words, in any case, and says so where it names none", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      await user.type(filterBox(), "LEGION REVIEWER");
      expect([...targetsOffered()].sort()).toEqual(
        [ROLE_TARGET, "role:legion-acme-acme-27-reviewer"].sort()
      );
      await user.clear(filterBox());
      await user.type(filterBox(), "zebra");
      expect(targetsOffered()).toEqual([]);
      expect(
        within(chooser() ?? document.body).getByText("No agent's name holds zebra.")
      ).toBeInTheDocument();
    } finally {
      at.done();
    }
  });

  test("while the registry is read the list says it loads, and the options take its place", async () => {
    const at = drawWithAgents();
    const answered = Promise.withResolvers<Agent[]>();
    at.agents.mockReturnValue(answered.promise);
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(document.querySelector("[data-thread-row]")).toBeTruthy());
      await user.click(screen.getByRole("button", { name: THREADS_WORDS.new_thread }));
      expect(await screen.findByText(THREADS_WORDS.loading_agents)).toBeInTheDocument();
      expect(offered()).toEqual([]);
      await act(async () => answered.resolve([...REGISTRY]));
      await waitFor(() => expect(offered().length).toBe(EXPECTED_TARGETS.length));
      expect(screen.queryByText(THREADS_WORDS.loading_agents)).toBeNull();
    } finally {
      at.done();
    }
  });

  test("a failed registry read draws its line with no Retry, and the next read draws the agents", async () => {
    const at = drawWithAgents();
    at.agents.mockRejectedValue(new TypeError("The registry could not be read."));
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(document.querySelector("[data-thread-row]")).toBeTruthy());
      await user.click(screen.getByRole("button", { name: THREADS_WORDS.new_thread }));
      const failed = `${ANSWER_LINES.threads_agents_unreadable} ${ANSWER_LINES.threads_agents_retry}`;
      expect(await screen.findByRole("alert")).toHaveTextContent(failed);
      expect(failed).toBe("Could not load the agents. The list tries again every 15 seconds.");
      expect(screen.queryByRole("button", { name: CONTROL_LABELS.retry })).toBeNull();
      at.agents.mockResolvedValue([...REGISTRY]);
      await readRegistryAgain(at.drawn.client);
      await waitFor(() => expect(option(ROLE_TARGET)).toBeDefined());
      expect(screen.queryByRole("alert")).toBeNull();
    } finally {
      at.done();
    }
  });
});

describe("New thread's message (content NEW-16 to NEW-19, R10, R11)", () => {
  test("no agent chosen or no words: Send is not offered", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      expect(sendButton(), "Send is offered with no agent and no words").toBeDisabled();
      await user.type(messageField(), WORDS);
      expect(sendButton(), "Send is offered with no agent chosen").toBeDisabled();
      await choose(user, ROLE_TARGET);
      expect(sendButton(), "Send is not offered once an agent and words are there").toBeEnabled();
      await user.clear(messageField());
      expect(sendButton(), "Send is offered with no words").toBeDisabled();
    } finally {
      at.done();
    }
  });

  test("a live agent that advertises no delivery mode: New thread says that a send to it records a failed attempt", async () => {
    // The session is live and listed, but its capabilities hold no delivery mode
    // (`deliveryModesOf`), as a session whose plugin cannot reach its conversation advertises.
    const at = drawWithAgents([plannerAgent({ capabilities: [], roles: [] })]);
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      await choose(user, "session:planner-session");
      await user.type(messageField(), WORDS);
      expect(box().textContent).toContain(ANSWER_LINES.threads_no_delivery);
    } finally {
      at.done();
    }
  });

  test("Send writes a root message to the chosen agent: a role its live holder takes as a plain message, a session by its own address; the box holds the words with Send busy", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    const answered = Promise.withResolvers<never>();
    const create = spyOn(api, "createMessage").mockReturnValue(answered.promise);
    try {
      await openNewThread(user);
      await choose(user, NO_ROLE_TARGET);
      await choose(user, ROLE_TARGET);
      await user.type(messageField(), WORDS);
      await user.click(sendButton());
      expect(create.mock.calls.map((call) => call.slice(0, 2)) as unknown[]).toEqual([
        [KEY, { body: WORDS, delivery: "steer", target: ROLE_TARGET }],
      ]);
      await waitFor(() => expect(messageField()).toBeDisabled());
      expect(sendButton()).toHaveTextContent(ANSWER_LINES.sending);
      expect(sendButton()).toBeDisabled();
      expect(messageField().value, "the send took the reader's words").toBe(WORDS);
    } finally {
      await act(async () => answered.resolve(CREATED as never));
      create.mockRestore();
      at.done();
    }
  });

  test("a session with no role is written to by its session's address", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    const create = spyOn(api, "createMessage").mockResolvedValue(CREATED as never);
    try {
      await openNewThread(user);
      await choose(user, NO_ROLE_TARGET);
      await user.type(messageField(), WORDS);
      await user.click(sendButton());
      await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
      expect(create.mock.calls[0]?.[1]).toEqual({
        body: WORDS,
        delivery: "steer",
        target: NO_ROLE_TARGET,
      });
    } finally {
      create.mockRestore();
      at.done();
    }
  });

  test("refused by Dispatch: the line says the design's words once with Retry, not Dispatch's own, the words stay, Send is held while it stands, Retry sends them again to a role no live session holds as an aside, and a new word lifts the hold", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    const create = spyOn(api, "createMessage").mockRejectedValue(REFUSAL);
    // The line the layouts draw for `new-refused` (content NEW-19, ST-12), once, with its Retry.
    const refusalLine = async () => {
      const line = await within(box()).findByRole("alert");
      expect(line).toHaveTextContent(ANSWER_LINES.threads_message_not_sent);
      expect(inPanel().getAllByText(ANSWER_LINES.threads_message_not_sent)).toHaveLength(1);
      expect(inPanel().queryByText(REFUSAL.message), "the line says Dispatch's words").toBeNull();
      return within(line).getByRole("button", { name: CONTROL_LABELS.retry });
    };
    try {
      await openNewThread(user);
      await choose(user, STOPPED_TARGET);
      await user.type(messageField(), WORDS);
      await user.click(sendButton());
      const retry = await refusalLine();
      expect(messageField().value, "the refusal took the reader's words").toBe(WORDS);
      expect(sendButton(), "Send is live beside the refusal").toBeDisabled();
      expect(create.mock.calls[0]?.[1]).toEqual({
        body: WORDS,
        delivery: "aside",
        target: STOPPED_TARGET,
      });
      await user.click(retry);
      await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
      expect(create.mock.calls[1]?.[1]).toEqual(create.mock.calls[0]?.[1]);
      await refusalLine();
      expect(sendButton()).toBeDisabled();
      await user.type(messageField(), " Now.");
      expect(sendButton(), "a new word left Send held").toBeEnabled();
    } finally {
      create.mockRestore();
      at.done();
    }
  });

  test("refused with no words of Dispatch's: the line says the message was not sent, not a reply", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    // A failure with no answer of Dispatch's: the write store holds a lost connection's send and
    // sends it again, so the line is for any other failure, such as an answer it cannot read.
    const create = spyOn(api, "createMessage").mockRejectedValue(
      new TypeError("The answer could not be read.")
    );
    try {
      await openNewThread(user);
      await choose(user, STOPPED_TARGET);
      await user.type(messageField(), WORDS);
      await user.click(sendButton());
      expect(await within(box()).findByRole("alert")).toHaveTextContent(
        ANSWER_LINES.threads_message_not_sent
      );
      expect(inPanel().queryByText(ANSWER_LINES.threads_reply_not_sent)).toBeNull();
      expect(messageField().value, "the refusal took the reader's words").toBe(WORDS);
    } finally {
      create.mockRestore();
      at.done();
    }
  });

  test("sent: the new thread opens at its address, drawn from Dispatch's answer with no lookup", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    const create = spyOn(api, "createMessage").mockResolvedValue(CREATED as never);
    const lookups = [
      spyOn(api, "getMessageThread"),
      spyOn(api, "getMessage"),
      spyOn(api, "getComment"),
      spyOn(api, "getAsk"),
    ];
    try {
      await openNewThread(user);
      await choose(user, STOPPED_TARGET);
      await user.type(messageField(), WORDS);
      await waitFor(() => expect(at.drawn.client.isFetching()).toBe(0));
      for (const lookup of lookups) lookup.mockClear();
      await user.click(sendButton());
      await waitFor(() =>
        expect(document.querySelector("[data-thread-record]")).toHaveAttribute(
          "data-thread-record",
          CREATED.id
        )
      );
      expect(panel(), "New thread stays open beside its sent thread").toBeUndefined();
      const root = document.querySelector<HTMLElement>(`[data-thread-entry="${CREATED.id}"]`);
      expect(root, "the opened thread draws no message").toBeTruthy();
      expect(root?.textContent).toContain(CREATED.body);
      for (const lookup of lookups) {
        expect(lookup, "the sent thread was looked up").not.toHaveBeenCalled();
      }
    } finally {
      for (const lookup of lookups) lookup.mockRestore();
      create.mockRestore();
      at.done();
    }
  });

  test("with the caret out of every box, Escape leaves New thread at the list's address", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      act(() => filterBox().blur());
      await user.keyboard("{Escape}");
      await waitFor(() => expect(panel(), "Escape left New thread open").toBeUndefined());
      expect(at.drawn.address()).toBe(threadsAt());
      expect(document.querySelector("[data-thread-row]")).toBeTruthy();
    } finally {
      at.done();
    }
  });

  test("Escape in the open list closes the list alone; one more Escape on the closed trigger leaves New thread; Escape in the box keeps its words", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      await user.type(messageField(), WORDS);
      // In the box: the box keeps its words, and New thread stays.
      await user.keyboard("{Escape}");
      expect(panel(), "Escape in the box left New thread").toBeDefined();
      expect(messageField().value).toBe(WORDS);
      // In the open list: the list closes, the caret goes to its trigger, New thread stays.
      await openList(user);
      await user.keyboard("{Escape}");
      await waitFor(() => expect(chooser(), "Escape left the list open").toBeNull());
      expect(panel(), "Escape in the open list left New thread").toBeDefined();
      expect(trigger()).toHaveFocus();
      expect(trigger()).toHaveAttribute("aria-expanded", "false");
      // On the closed trigger: New thread goes, and the list stands at its address.
      await user.keyboard("{Escape}");
      await waitFor(() =>
        expect(panel(), "Escape on the trigger left New thread open").toBeUndefined()
      );
      expect(at.drawn.address()).toBe(threadsAt());
    } finally {
      at.done();
    }
  });

  test("New thread stands in the card's frame under its head band, its box labelled Message, and once an agent is chosen To and the agent stand at the left of the send's line", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      const frame = panel() as HTMLElement;
      expect(frame).toHaveClass("rounded-lg", "border");
      const head = within(frame).getByRole("heading", { name: THREADS_WORDS.new_thread });
      expect(frame.firstElementChild).toBe(head.closest("header"));
      expect(frame).toHaveAccessibleName(THREADS_WORDS.new_thread);
      // The box's visible label, over its field.
      const label = within(box()).getByText(THREADS_WORDS.message_box, { selector: "label" });
      expect(label).toHaveClass("text-xs");
      expect(label.compareDocumentPosition(messageField())).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
      await choose(user, ROLE_TARGET);
      const send = sendButton();
      const line = send.parentElement as HTMLElement;
      const to = within(line).getByText(new RegExp(`^${THREADS_WORDS.box.to}`));
      // "To ‹agent›" is the line's first part, at its left, and the send ends the line.
      expect(line.firstElementChild?.contains(to)).toBe(true);
      expect(line.firstElementChild?.textContent).toContain(ROLE_HOLDER.title);
      expect(line.lastElementChild).toBe(send);
      expect(send).toHaveClass("ml-auto");
    } finally {
      at.done();
    }
  });

  test("NEW-11, U1: a stopped role keeps the chooser's name on the trigger, the post line and the To line, is sent to as an aside at its role, and takes its holder's live title once the registry lists one", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    const create = spyOn(api, "createMessage").mockReturnValue(new Promise<never>(() => {}));
    try {
      await openNewThread(user);
      await choose(user, STOPPED_TARGET);
      expect(trigger()).toHaveAccessibleName(`${THREADS_WORDS.chooser} Reviewer`);
      expect(toLine()).toBe(`${THREADS_WORDS.box.to} Reviewer`);
      await toPost(user);
      expect(panel()?.textContent).toContain(`${THREADS_WORDS.on_issue_naming} Reviewer`);
      await user.click(inPanel().getByRole("button", { name: THREADS_WORDS.write_message }));
      await user.type(messageField(), WORDS);
      await user.click(sendButton());
      expect(create.mock.calls.map((call) => call.slice(0, 2)) as unknown[]).toEqual([
        [KEY, { body: WORDS, delivery: "aside", target: "role:legion-p-core-1-reviewer" }],
      ]);
      const holder = plannerAgent({
        roles: [REVIEWER_TOKEN],
        session_id: "reviewer-live",
        title: "Legion reviewer · P-CORE-1",
      });
      at.agents.mockResolvedValue([...REGISTRY, holder]);
      await readRegistryAgain(at.drawn.client);
      await waitFor(() =>
        expect(trigger()).toHaveAccessibleName(`${THREADS_WORDS.chooser} ${holder.title}`)
      );
      expect(toLine()).toBe(`${THREADS_WORDS.box.to} ${holder.title}`);
      expect(at.agents, "the recipient's lines read the registry").toHaveBeenCalledTimes(2);
    } finally {
      create.mockRestore();
      at.done();
    }
  });

  test("NEW-11, U1: a session the registry stops listing keeps the chooser's name on the trigger, the post line and the To line, and is still sent to at its session's address", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    const create = spyOn(api, "createMessage").mockReturnValue(new Promise<never>(() => {}));
    try {
      await openNewThread(user);
      await choose(user, NO_ROLE_TARGET);
      at.agents.mockResolvedValue(REGISTRY.filter((agent) => agent !== NO_ROLE));
      await readRegistryAgain(at.drawn.client);
      await openList(user);
      expect(option(NO_ROLE_TARGET), "the session is still listed").toHaveAccessibleName(
        "agent-1, Not running"
      );
      await user.keyboard("{Escape}");
      expect(trigger()).toHaveAccessibleName(`${THREADS_WORDS.chooser} agent-1`);
      expect(toLine()).toBe(`${THREADS_WORDS.box.to} agent-1`);
      await toPost(user);
      expect(panel()?.textContent).toContain(`${THREADS_WORDS.on_issue_naming} agent-1`);
      await user.click(inPanel().getByRole("button", { name: THREADS_WORDS.write_message }));
      await user.type(messageField(), WORDS);
      await user.click(sendButton());
      expect(create.mock.calls.map((call) => call.slice(0, 2)) as unknown[]).toEqual([
        [KEY, { body: WORDS, delivery: "aside", target: NO_ROLE_TARGET }],
      ]);
      expect(at.agents, "the recipient's lines read the registry").toHaveBeenCalledTimes(2);
    } finally {
      create.mockRestore();
      at.done();
    }
  });

  for (const role of [false, true]) {
    test(`NEW-11, U1: a ${role ? "stopped-role" : "session"} pick keeps its renamed display after registry removal and mode changes without changing message or mention payloads`, async () => {
      const at = drawWithAgents();
      const user = userEvent.setup();
      const message = spyOn(api, "createMessage").mockReturnValue(new Promise<never>(() => {}));
      const post = spyOn(api, "createComment").mockReturnValue(new Promise<never>(() => {}));
      const target = role ? STOPPED_TARGET : WRITER_TARGET;
      const pickedName = role ? "Reviewer" : "agent-4";
      const live = role
        ? plannerAgent({
            roles: [REVIEWER_TOKEN],
            session_id: REVIEWER.session_id,
            title: "Current recipient",
          })
        : { ...WRITER, title: "Current recipient" };
      const others = REGISTRY.filter((agent) => agent.session_id !== live.session_id);
      const expectName = async (name: string) => {
        expect(trigger()).toHaveAccessibleName(`${THREADS_WORDS.chooser} ${name}`);
        expect(toLine()).toBe(`${THREADS_WORDS.box.to} ${name}`);
        await toPost(user);
        expect(trigger()).toHaveAccessibleName(`${THREADS_WORDS.chooser_optional} ${name}`);
        expect(panel()?.textContent).toContain(`${THREADS_WORDS.on_issue_naming} ${name}`);
        await user.click(inPanel().getByRole("button", { name: THREADS_WORDS.write_message }));
        expect(trigger()).toHaveAccessibleName(`${THREADS_WORDS.chooser} ${name}`);
        expect(toLine()).toBe(`${THREADS_WORDS.box.to} ${name}`);
      };
      try {
        await openNewThread(user);
        await choose(user, target);
        await user.type(messageField(), WORDS);
        await expectName(pickedName);
        at.agents.mockResolvedValue([...others, live]);
        await readRegistryAgain(at.drawn.client);
        await expectName("Current recipient");
        at.agents.mockResolvedValue([...others, { ...live, title: "Renamed recipient" }]);
        await readRegistryAgain(at.drawn.client);
        await expectName("Renamed recipient");
        at.agents.mockResolvedValue(others);
        await readRegistryAgain(at.drawn.client);
        await expectName("Renamed recipient");
        expect(messageField().value).toBe(WORDS);
        await user.click(sendButton());
        await waitFor(() => expect(message).toHaveBeenCalledTimes(1));
        expect(message.mock.calls[0]?.slice(0, 2) as unknown[]).toEqual([
          KEY,
          { body: WORDS, delivery: "aside", target },
        ]);
        await toPost(user);
        expect(trigger()).toHaveAccessibleName(
          `${THREADS_WORDS.chooser_optional} Renamed recipient`
        );
        expect(panel()?.textContent).toContain(
          `${THREADS_WORDS.on_issue_naming} Renamed recipient`
        );
        await user.click(postField());
        await user.paste("Post after removal.");
        await user.click(sendButton());
        await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
        const [key, input] = post.mock.calls[0] ?? [];
        expect(key).toBe(KEY);
        const reference = role
          ? "dispatch://role/legion-p-core-1-reviewer"
          : `dispatch://agent/${WRITER.session_id}`;
        expect(input?.body).toBe(`[@${pickedName}](${reference})\n\nPost after removal.`);
        expect(draftParties(input?.body ?? "").targets).toEqual([target]);
        expect(at.agents, "the display snapshot starts no registry read").toHaveBeenCalledTimes(4);
      } finally {
        message.mockRestore();
        post.mockRestore();
        at.done();
      }
    });
  }
});

describe("New thread's post on the issue (content NEW-3, NEW-17, NEW-18)", () => {
  test("a post names no agent where none is chosen: the label reads Agent (optional), the line reads On the issue, and Send writes the words alone", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    const create = spyOn(api, "createComment").mockResolvedValue(POSTED as never);
    try {
      await openNewThread(user);
      await toPost(user);
      expect(inPanel().getByRole("button", { name: THREADS_WORDS.write_post })).toHaveAttribute(
        "aria-pressed",
        "true"
      );
      expect(trigger()).toHaveAccessibleName(
        `${THREADS_WORDS.chooser_optional} ${THREADS_WORDS.choose_agent}`
      );
      expect(inPanel().getByText(THREADS_WORDS.on_issue, { exact: true })).toBeInTheDocument();
      await user.click(postField());
      await user.paste(WORDS);
      await user.click(sendButton());
      await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
      const [key, input] = create.mock.calls[0] ?? [];
      expect(key).toBe(KEY);
      expect(input?.body).toBe(WORDS);
      expect(draftParties(input?.body ?? "").named, "a post with no agent named one").toBe(false);
      // The new thread opens at the id of the comment Dispatch answered.
      await waitFor(() =>
        expect(document.querySelector("[data-thread-record]")).toHaveAttribute(
          "data-thread-record",
          POSTED.id
        )
      );
    } finally {
      create.mockRestore();
      at.done();
    }
  });

  test("a post names the agent chosen last, and the line under the choice names it", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    const create = spyOn(api, "createComment").mockResolvedValue(POSTED as never);
    try {
      await openNewThread(user);
      await toPost(user);
      await choose(user, NO_ROLE_TARGET);
      await choose(user, ROLE_TARGET);
      expect(panel()?.textContent).toContain(
        `${THREADS_WORDS.on_issue_naming} ${ROLE_HOLDER.title}`
      );
      expect(postField().value, "the pick wrote into the reader's words").toBe("");
      await user.click(postField());
      await user.paste(WORDS);
      await user.click(sendButton());
      await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
      const body = create.mock.calls[0]?.[1].body ?? "";
      expect(draftParties(body).targets).toEqual([ROLE_TARGET]);
      expect(body.endsWith(`\n\n${WORDS}`), body).toBe(true);
    } finally {
      create.mockRestore();
      at.done();
    }
  });

  test("a post with an agent and no words is refused, and sends nothing", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    const create = spyOn(api, "createComment").mockResolvedValue(POSTED as never);
    try {
      await openNewThread(user);
      await toPost(user);
      await choose(user, ROLE_TARGET);
      await user.click(sendButton());
      expect(await within(box()).findByText("Write something first.")).toBeInTheDocument();
      expect(create).not.toHaveBeenCalled();
    } finally {
      create.mockRestore();
      at.done();
    }
  });

  test("each mode keeps its own words: the post's stay through a trip to the message and back", async () => {
    const at = drawWithAgents();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      await user.type(messageField(), "To the agent.");
      await toPost(user);
      expect(postField().value).toBe("");
      await user.click(postField());
      await user.paste("On the issue.");
      await user.click(inPanel().getByRole("button", { name: THREADS_WORDS.write_message }));
      expect(messageField().value).toBe("To the agent.");
      await toPost(user);
      expect(postField().value).toBe("On the issue.");
    } finally {
      at.done();
    }
  });
});
