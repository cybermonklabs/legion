import { setTimeout as sleep } from "node:timers/promises";
import { isDeepStrictEqual } from "node:util";

import type { Message, MessageDelivery, MessageRead } from "../web/src/api/types";
import {
  type FakeSession,
  sessionResolutionHold,
  setLiveSessions,
  setSessionRecord,
  setSessionResolutionHeld,
  setSessionSendState,
  setSessionState,
} from "./agents";
import { listAgentMessages, queuedEnvelopesOf } from "./api";
import { controlRow } from "./filters";
import { answerTo } from "./keyed-writes";
import { sessionIds } from "./session-ids";
import { type Browser, expect, type Locator, type Page, type Response, test } from "./test";
import { asUser } from "./users";

const OBSERVE_MS = 15_000;
const POLL_MS = 50;
const REGISTRY_MS = 30_000;

function session(key: keyof typeof sessionIds, title: string): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: `/workspaces/${key}`,
    machine_id: "build-host",
    roles: [],
    session_id: sessionIds[key],
    title,
  };
}

const running = session("planner", "Builder");
const stalled = session("tester", "Checker");
const absent = session("reviewer", "Scribe");

const SEND_PATH = `/api/v1/agents/${absent.session_id}/messages`;

interface PageRead {
  readonly attempt: number | null;
  readonly at: number;
  readonly envelopeId: string | null;
  readonly id: string;
  readonly path: string;
  readonly state: string | null;
}

interface Sent {
  readonly loads: readonly string[];
  readonly posted: Message;
  readonly reads: readonly PageRead[];
  note(event: string, facts?: object, at?: number): void;
}

interface Observed {
  readonly correlated: boolean;
  readonly envelopes: number;
  readonly pageRead: string | null;
  readonly server: string | null;
  readonly storedForLater: boolean;
}

const SETTLED: Observed = {
  correlated: true,
  envelopes: 1,
  pageRead: "queued",
  server: "queued",
  storedForLater: true,
};

function composeDialog(page: Page): Locator {
  return page.getByRole("dialog", { name: "New message" });
}

function outcomeOf(page: Page, sessionId: string): Locator {
  return composeDialog(page).locator(`[data-compose-outcome="${sessionId}"]`);
}

function attemptOf(message: Pick<Message, "deliveries"> | undefined): MessageDelivery | undefined {
  return message?.deliveries?.at(-1);
}

async function openRecipients(page: Page): Promise<Locator> {
  await composeDialog(page)
    .getByRole("button", { name: /^Recipients/ })
    .click();
  const list = page.getByRole("listbox", { name: "Recipients options" });
  await expect(list).toBeVisible();
  return list;
}

async function closeRecipients(page: Page): Promise<void> {
  await page.keyboard.press("Escape");
  await expect(page.getByRole("listbox", { name: "Recipients options" })).toHaveCount(0);
  await expect(composeDialog(page)).toBeVisible();
}

async function pickThenLoseTheAbsent(
  page: Page,
  titles: readonly string[],
  line: string
): Promise<void> {
  await controlRow(page).getByRole("button", { exact: true, name: "New message" }).click();
  const list = await openRecipients(page);
  for (const title of titles) {
    const option = list.getByRole("option", { exact: true, name: title });
    await expect(option).toBeVisible({ timeout: REGISTRY_MS });
    await option.click();
  }
  await closeRecipients(page);
  await setSessionRecord(absent.session_id, "absent");
  await expect(async () => {
    await openRecipients(page);
    await closeRecipients(page);
    await expect(
      composeDialog(page).locator(`[data-compose-state="${absent.session_id}"]`)
    ).toContainText(line, { timeout: 1_000 });
  }).toPass({ timeout: REGISTRY_MS });
}

async function sendTheBroadcastBefore(page: Page): Promise<void> {
  await setLiveSessions([running, stalled, absent]);
  await setSessionState(stalled.session_id, "unresponsive");
  await setSessionSendState(stalled.session_id, "stopped");
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/");
  await pickThenLoseTheAbsent(
    page,
    [running.title, stalled.title, absent.title],
    "otherwise the send leaves it out"
  );
  const dialog = composeDialog(page);
  await dialog.getByRole("textbox", { name: "Broadcast message" }).fill("Freeze at five, please.");
  await dialog.getByRole("button", { name: "Send to 3" }).click();
  await expect(outcomeOf(page, running.session_id)).toContainText("Sent");
  await expect(outcomeOf(page, stalled.session_id)).toContainText("Stored for later");
  await expect(outcomeOf(page, absent.session_id)).toContainText("Left out");
  await dialog.getByRole("button", { name: "Done" }).click();
  await page.mouse.move(0, 0);
  await expect(dialog).toHaveCount(0);
}

async function withASendToTheAbsent(
  browser: Browser,
  body: (page: Page) => Promise<void>
): Promise<void> {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await sendTheBroadcastBefore(page);
    await setLiveSessions([running, stalled, absent]);
    await pickThenLoseTheAbsent(
      page,
      [absent.title],
      "Not listed: the receipt will say whether delivery was stored or failed"
    );
    await composeDialog(page)
      .getByRole("textbox", { name: "Comment" })
      .fill("Pick this up when you are back.");
    await body(page);
  } finally {
    try {
      await setSessionResolutionHeld(absent.session_id, false);
    } finally {
      await alice.close();
    }
  }
}

async function pressSend(page: Page, label: string): Promise<Sent> {
  const info = test.info();
  const loads: string[] = [];
  const reads: PageRead[] = [];
  const pressed = performance.now();
  const note: Sent["note"] = (event, facts = {}, at = performance.now()) => {
    const line = `+${(at - pressed).toFixed(1)} ms ${event} ${JSON.stringify(facts)}`;
    info.annotations.push({ description: line, type: `diagnostic ${label} timeline` });
    console.log(`COMPOSE_DELIVERY ${label} ${line}`);
  };
  const record = async (response: Response) => {
    const at = performance.now();
    const { pathname } = new URL(response.url());
    const method = response.request().method();
    if (method === "POST" && pathname === SEND_PATH) {
      const message = (await response.json()) as Message;
      const attempt = attemptOf(message);
      note(
        "POST answer",
        { attempt: attempt?.attempt, id: message.id, state: attempt?.state, status: response.status() },
        at
      );
    }
    if (method !== "GET" || !/^\/api\/v1\/messages\/[^/]+$/.test(pathname)) return;
    const { message } = (await response.json()) as MessageRead;
    if (message.target !== `session:${absent.session_id}`) return;
    const attempt = attemptOf(message);
    const read = {
      attempt: attempt?.attempt ?? null,
      at,
      envelopeId: attempt?.envelope_id ?? null,
      id: message.id,
      path: pathname,
      state: attempt?.state ?? null,
    };
    const firstSettled =
      read.state !== "pending" && reads.every((earlier) => earlier.state === "pending");
    reads.push(read);
    reads.sort((left, right) => left.at - right.at);
    note(
      "message GET",
      {
        attempt: read.attempt,
        id: read.id,
        path: pathname,
        state: read.state,
        status: response.status(),
      },
      at
    );
    if (firstSettled) {
      note("first non-pending GET", { envelope_id: read.envelopeId, state: read.state }, at);
    }
  };
  page.on("load", () => {
    loads.push(page.url());
    note("document load", { url: page.url() });
  });
  page.on("response", (response) => {
    record(response).catch((error: unknown) =>
      note("answer not read", { error: String(error), url: response.url() })
    );
  });
  const answer = answerTo(page, "POST", SEND_PATH);
  note("Send", { path: SEND_PATH });
  await composeDialog(page).getByRole("button", { name: "Send" }).click();
  return { loads, note, posted: (await (await answer).json()) as Message, reads };
}

async function expectPendingWhileHeld(page: Page, { note, posted, reads }: Sent): Promise<void> {
  expect(posted.deliveries, "the POST's answer").toEqual([
    expect.objectContaining({ attempt: 1, state: "pending" }),
  ]);
  await expect
    .poll(() => reads.length, { message: "the page's reads of the message" })
    .toBeGreaterThan(0);
  expect(reads[0]?.path).toBe(`/api/v1/messages/${posted.id}`);
  expect(reads[0], "the page's first read of the message").toMatchObject({
    attempt: 1,
    id: posted.id,
    state: "pending",
  });
  await expect(outcomeOf(page, absent.session_id)).toContainText("On its way");
  await expect
    .poll(async () => (await sessionResolutionHold(absent.session_id)).reads, {
      message: "the relay's lookups held at the listener",
    })
    .toBeGreaterThan(0);
  expect(await queuedEnvelopesOf(posted.id), "the envelopes of a held relay").toEqual([]);
  note("pending while the relay is held", {
    envelopes: 0,
    hold: await sessionResolutionHold(absent.session_id),
    outcome: await outcomeOf(page, absent.session_id).textContent(),
  });
}

async function observeSettlement(page: Page, { note, posted, reads }: Sent): Promise<Observed> {
  const until = performance.now() + OBSERVE_MS;
  const known = new Set<string>();
  let noted = "";
  for (;;) {
    const thread = (await listAgentMessages(absent.session_id)).find(
      (read) => read.message.id === posted.id
    );
    const envelopes = await queuedEnvelopesOf(posted.id);
    const outcome = (await outcomeOf(page, absent.session_id).textContent()) ?? "";
    const settled = reads.find((read) => read.id === posted.id && read.state !== "pending");
    const seen: Observed = {
      correlated:
        settled !== undefined &&
        envelopes.length === 1 &&
        envelopes[0]?.event_id === settled.envelopeId,
      envelopes: envelopes.length,
      pageRead: settled?.state ?? null,
      server: attemptOf(thread?.message)?.state ?? null,
      storedForLater: outcome.includes("Stored for later"),
    };
    for (const { event_id, subject } of envelopes) {
      if (known.has(event_id)) continue;
      known.add(event_id);
      note("envelope recorded", { event_id, subject });
    }
    const words = JSON.stringify({ ...seen, outcome });
    if (words !== noted) note("observed", { ...seen, outcome });
    noted = words;
    if (isDeepStrictEqual(seen, SETTLED)) return seen;
    if (performance.now() >= until) {
      note("the observation bound ended", { bound_ms: OBSERVE_MS, ...seen });
      return seen;
    }
    await sleep(POLL_MS);
  }
}

test("diagnostic 1a: a held relay reads pending, then queued after release", async ({ browser }) => {
  await withASendToTheAbsent(browser, async (page) => {
    await setSessionResolutionHeld(absent.session_id, true);
    const sent = await pressSend(page, "1a");
    await expectPendingWhileHeld(page, sent);
    sent.note("release");
    await setSessionResolutionHeld(absent.session_id, false);
    expect(await observeSettlement(page, sent)).toEqual(SETTLED);
    expect(
      sent.reads.find((read) => read.id === sent.posted.id && read.state !== "pending")
    ).toMatchObject({
      attempt: 1,
      id: sent.posted.id,
      path: `/api/v1/messages/${sent.posted.id}`,
      state: "queued",
    });
    expect(sent.loads, "the documents loaded after Send").toEqual([]);
  });
});

test("diagnostic 1b: a relay held through the bound never queues or records an envelope", async ({
  browser,
}) => {
  await withASendToTheAbsent(browser, async (page) => {
    await setSessionResolutionHeld(absent.session_id, true);
    const sent = await pressSend(page, "1b");
    await expectPendingWhileHeld(page, sent);
    try {
      const seen = await observeSettlement(page, sent);
      const hold = await sessionResolutionHold(absent.session_id);
      sent.note("the relay is still held", hold);
      expect(hold.held).toBe(true);
      expect(seen).toMatchObject({ correlated: false, envelopes: 0, storedForLater: false });
      expect(sent.reads.some((read) => read.state === "queued")).toBe(false);
      expect(seen.pageRead).not.toBe("queued");
      expect(seen.server).not.toBe("queued");
    } finally {
      sent.note("cleanup release after the observation");
      await setSessionResolutionHeld(absent.session_id, false);
    }
  });
});

test("diagnostic 1c: an ordinary send to an absent session ends queued with one envelope", async ({
  browser,
}) => {
  await withASendToTheAbsent(browser, async (page) => {
    const seen = await observeSettlement(page, await pressSend(page, "1c"));
    expect(seen).toMatchObject({ envelopes: 1, server: "queued" });
  });
});
