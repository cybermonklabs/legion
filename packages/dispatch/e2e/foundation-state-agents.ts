import type { Response } from "@playwright/test";
import {
  agentRow,
  listedSession,
  openAgents,
  seedUnreadReply,
  setLiveSessions,
  setSessionLastSeen,
  setSessionSendStatus,
  setSessionState,
} from "./agents";
import {
  createAgentMessage,
  createAsk,
  createBroadcast,
  createComment,
  createIssue,
  createMessage,
  createProject,
  editMessage,
  getAgentStates,
  getBroadcast,
  listAgentMessages,
  publishAgentStreamFrame,
  replyToMessageDelivery,
} from "./api";
import { recordClipboard } from "./clipboard";
import { seedSessionGroupsFixture } from "./delivery-seed";
import {
  type HeaderField,
  type HeaderScenario,
  type HeaderSurface,
  type HeaderWrite,
  readHeaderSurface,
} from "./foundation-state-driver";
import { pendingWrites } from "./keyed-writes";
import { frontLiveView } from "./live-views";
import { DRAW_HOST, openMachine, PERSON_SOCKET, seedDrawnMachine } from "./machines";
import { createSessionGroup } from "./table-controls";
import { expect, type Locator, type Page } from "./test";

const SESSION = "019a1c21-6d4b-7e8a-bf39-4a1b5c8d9e21";
const AGENT = "Header agent";
const BODY = "Read the [sender's page](/people/alice).";
const AGENT_ROW_KEY = "features/agents/AgentsPage.tsx::AgentRow";
const TARGETED_KEY = "features/agents/AgentsPage.tsx::AgentTargetedMessage";
const RECIPIENT_KEY = "features/agents/BroadcastPage.tsx::BroadcastRecipientRow";
const FAILED_DELIVERY_WORDS =
  /^Failed: .+\. Retry won't deliver it twice unless the session restarted since it was sent\.$/u;

async function seedSession(roles = ["reviewer"], lastSeen = Date.now() - 5_000): Promise<void> {
  await setLiveSessions([
    {
      ...listedSession(SESSION, AGENT),
      capabilities: ["aside", "btw", "steer"],
      dir: "/workspaces/header-agent",
      host: "header-host",
      machine_id: "header-host",
      roles,
      last_seen: lastSeen,
    },
  ]);
}

async function openSessionRow(page: Page): Promise<Locator> {
  await openAgents(page);
  const row = agentRow(page, SESSION);
  const toggle = row.locator("[data-agent-toggle]");
  await toggle.click();
  await expect(toggle).toHaveAttribute("aria-expanded", "true");
  return row;
}

function retryDelivery(
  page: Page,
  root: Locator,
  messageId: string,
  done: () => Promise<void>
): HeaderWrite {
  const retry = root.getByRole("button", { name: "Retry", exact: true });
  const changes = pendingWrites(page);
  return {
    completion: "mounted",
    pattern: `**/messages/${messageId}/deliveries`,
    method: "POST",
    start: () => retry.click(),
    pending: async () => {
      await expect(retry).toHaveAttribute("aria-disabled", "true");
    },
    failed: async () => {
      await expect(changes).toContainText("foundation header write refused");
      await expect(changes.getByRole("button", { name: "Retry", exact: true })).toBeVisible();
    },
    retry: () => changes.getByRole("button", { name: "Retry", exact: true }).click(),
    done,
  };
}

async function failedMessage() {
  await seedSession();
  await setSessionSendStatus(SESSION, 503);
  const message = await createAgentMessage(SESSION, { body: BODY, delivery: "aside" });
  await expect
    .poll(async () => {
      const reads = await listAgentMessages(SESSION);
      return reads.find((read) => read.message.id === message.id)?.message.deliveries?.at(-1)
        ?.state;
    })
    .toBe("failed");
  await setSessionSendStatus(SESSION, 200);
  return message;
}

async function broadcast(failed: boolean) {
  await seedSession();
  if (failed) await setSessionSendStatus(SESSION, 503);
  const sent = await createBroadcast({ body: BODY, delivery: "aside", session_ids: [SESSION] });
  expect(sent.excluded, "The real broadcast includes its seeded session").toEqual([]);
  const recipient = sent.recipients?.[0];
  if (recipient === undefined) throw new Error("The real broadcast has no seeded recipient");
  if (failed) {
    await expect
      .poll(
        async () => (await getBroadcast(sent.id)).recipients?.[0]?.message.deliveries?.at(-1)?.state
      )
      .toBe("failed");
    await setSessionSendStatus(SESSION, 200);
  }
  return { sent, recipient };
}

export const scenarios: readonly HeaderScenario[] = [
  {
    key: "features/agent-view/AgentThread.tsx::UserMessage",
    baseKeys: [],
    async mount(page, width) {
      await seedSession();
      await createProject({ key: "STAT", name: "Header states" });
      const issue = await createIssue({ project: "STAT", title: "Attributed user turn" });
      const message = await createMessage(
        issue.key,
        { body: BODY, delivery: "aside", target: `session:${SESSION}` },
        { login: "bob" }
      );
      await publishAgentStreamFrame(SESSION, { frames: [], session_id: SESSION, v: 1 }, "replay");
      await page.goto(`/agents/${SESSION}/live`);
      const root = frontLiveView(page).getByTestId("agent-message-other");
      await expect(root, `UserMessage idle ${width}px: actual attributed message`).toHaveCount(1);
      await expect(root).toContainText("Read the sender's page.");
      const header = root.locator(".design-row");
      const author = header.locator('[data-row-part="attribution"]');
      const issueField = header.locator('[data-row-part="words"]');
      await expect(author).toHaveText("bob");
      await expect(issueField).toHaveText(`· ${issue.key}`);
      return {
        root,
        header,
        title: root.locator(".dispatch-markdown p").first(),
        firstControl: root.getByRole("link", { name: "sender's page" }),
        fields: [
          { id: "author", place: "who", locator: author, expected: "bob" },
          { id: "issue", place: "issue", locator: issueField, expected: `· ${issue.key}` },
        ],
        aliases: { [message.created_at]: "{message-created-at}" },
      };
    },
  },
  {
    key: "features/agent-view/AgentThread.tsx::AssistantMessage",
    baseKeys: [],
    variantIds: ["running"],
    async mount(page, width, mode) {
      await seedSession();
      const replay = async (streaming: boolean, seq: number) => {
        const frame = {
          kind: "message",
          message: {
            at: 2_000,
            id: "header-assistant",
            model: "fixture/header-model",
            parts: [{ text: BODY, type: "text" }],
            role: "assistant",
            streaming,
          },
          seq,
          v: 1,
        };
        if (seq === 1) {
          await publishAgentStreamFrame(
            SESSION,
            { frames: [frame], session_id: SESSION, v: 1 },
            "replay"
          );
        } else {
          await publishAgentStreamFrame(SESSION, frame);
        }
      };
      await replay(mode === "head", 1);
      await page.goto(`/agents/${SESSION}/live`);
      const root = frontLiveView(page).getByTestId("agent-message-assistant");
      await expect(root, `AssistantMessage idle ${width}px: actual replayed turn`).toHaveCount(1);
      const header = root.locator(".design-row");
      await expect(root.getByTestId("agent-message-model")).toHaveText("fixture/header-model");
      const surface: HeaderSurface = {
        root,
        header,
        title: root.locator(".dispatch-markdown p").first(),
        firstControl: root.getByRole("link", { name: "sender's page" }),
        fields: [
          {
            id: "model",
            place: "who",
            locator: root.getByTestId("agent-message-model"),
            expected: "fixture/header-model",
          },
        ],
      };
      if (mode === "base") return surface;
      const running = root.getByTestId("agent-message-running");
      await expect(running).toHaveText("writing…");
      const reading = await readHeaderSurface(
        {
          ...surface,
          fields: [
            ...surface.fields,
            { id: "running", place: "status", locator: running, expected: "writing…" },
          ],
        },
        `AssistantMessage running ${width}px`
      );
      await replay(false, 2);
      await expect(running).toHaveCount(0);
      return { ...surface, variants: [{ id: "running", reading }] };
    },
  },
  {
    key: TARGETED_KEY,
    completion: { mode: "mounted", anchor: TARGETED_KEY },
    variantIds: ["edited", "failed-delivery"],
    async mount(page, width, mode) {
      const message = await failedMessage();
      const row = await openSessionRow(page);
      const root = row.locator(`[data-turn="message:${message.id}"]`);
      await expect(root, `${TARGETED_KEY} idle ${width}px: stored failed delivery`).toBeVisible();
      await expect(root.getByText(/^Failed:/u)).toBeVisible();
      const title = root.locator(".dispatch-markdown p").first();
      const firstControl = root.getByRole("button", { name: "Reply", exact: true });
      const legacy = root
        .locator("p")
        .filter({ has: page.locator("time") })
        .first();
      const base: HeaderSurface = {
        root,
        header: legacy,
        title,
        firstControl,
        fields: [
          { id: "author", place: "who", locator: legacy.locator(":scope > span").first() },
          { id: "created-at", place: "time", locator: legacy.locator("time") },
        ],
      };
      const aliases = { [message.created_at]: "{message-created-at}" };
      if (mode === "base") return { ...base, base, aliases };
      const header = root.locator(".design-card-header").first();
      const failedAttempt = (await listAgentMessages(SESSION))
        .find((read) => read.message.id === message.id)
        ?.message.deliveries?.at(-1);
      if (failedAttempt?.error == null)
        throw new Error("The seeded failed delivery has no saved cause");
      await expect(root.locator(":scope > p")).toContainText(failedAttempt.error);
      const failedReading = await readHeaderSurface(
        {
          root,
          header,
          title,
          firstControl,
          fields: [
            {
              id: "author",
              place: "who",
              locator: header.locator('[data-place="who"]'),
              expected: "alice",
            },
            { id: "created-at", place: "time", locator: header.locator("time") },
            { id: "body", place: "content", locator: title, expected: "Read the sender's page." },
            { id: "reply", place: "content", locator: firstControl, expected: "" },
            {
              id: "delivery",
              place: "content",
              locator: root.locator(":scope > p"),
              expected: FAILED_DELIVERY_WORDS,
            },
            {
              id: "retry",
              place: "content",
              locator: root.getByRole("button", { name: "Retry", exact: true }),
              expected: "Retry",
            },
            {
              id: "use-btw",
              place: "content",
              locator: root.getByRole("button", { name: "Use BTW instead", exact: true }),
              expected: "Use BTW instead",
            },
            {
              id: "use-steer",
              place: "content",
              locator: root.getByRole("button", { name: "Use Send instead", exact: true }),
              expected: "Use Send instead",
            },
          ],
        },
        `${TARGETED_KEY} failed delivery ${width}px`
      );
      await createProject({ key: "TARG", name: "Edited targeted headers" });
      const owner = await createIssue({ project: "TARG", title: "Edited targeted message owner" });
      const edited = await createMessage(owner.key, {
        body: "The first targeted wording.",
        delivery: "aside",
        target: `session:${SESSION}`,
      });
      await editMessage(edited.id, { body: "The corrected targeted wording." });
      const editedRoot = row.locator(`[data-turn="message:${edited.id}"]`);
      const editedHeader = editedRoot.locator(".design-card-header").first();
      await expect(editedHeader.locator('[data-place="status"]')).toHaveText("edited");
      const editedReading = await readHeaderSurface(
        {
          root: editedRoot,
          header: editedHeader,
          title: editedRoot.locator(".dispatch-markdown p").first(),
          firstControl: editedRoot.getByRole("button", { name: "Reply", exact: true }),
          fields: [
            {
              id: "author",
              place: "who",
              locator: editedHeader.locator('[data-place="who"]'),
              expected: "alice",
            },
            { id: "created-at", place: "time", locator: editedHeader.locator("time") },
            {
              id: "edited",
              place: "status",
              locator: editedHeader.locator('[data-place="status"]'),
              expected: "edited",
            },
            {
              id: "body",
              place: "content",
              locator: editedRoot.locator(".dispatch-markdown p").first(),
              expected: "The corrected targeted wording.",
            },
          ],
        },
        `${TARGETED_KEY} edited ${width}px`
      );
      await row.getByRole("button", { name: "Show 1 older", exact: true }).click();
      await expect(root).toBeVisible();
      return {
        root,
        header,
        title,
        firstControl,
        base,
        aliases,
        variants: [
          {
            id: "edited",
            reading: editedReading,
            aliases: { [edited.created_at]: "{message-created-at}" },
          },
          { id: "failed-delivery", reading: failedReading, aliases },
        ],
        fields: [
          { id: "author", place: "who", locator: header.locator('[data-place="who"]') },
          { id: "created-at", place: "time", locator: header.locator("time") },
        ],
        write: retryDelivery(page, root, message.id, async () => {
          await expect
            .poll(async () => {
              const reads = await listAgentMessages(SESSION);
              return reads
                .find((read) => read.message.id === message.id)
                ?.message.deliveries?.at(-1)?.state;
            })
            .toBe("sent");
          await expect(root.getByText(`Sent to ${AGENT} (Aside)`, { exact: true })).toBeVisible();
          await expect(pendingWrites(page)).toHaveCount(0);
        }),
      };
    },
  },
  {
    key: AGENT_ROW_KEY,
    completion: { mode: "mounted", anchor: AGENT_ROW_KEY },
    async mount(page, width, mode) {
      const now = Date.now();
      const roles = [
        "reviewer",
        "role-02",
        "role-03",
        "role-04",
        "role-05",
        "role-06",
        "role-07",
        "role-08",
        "role-09",
        "role-10",
        "role-11",
      ];
      await seedSession(roles, now - 600_000);
      await createProject({ key: "STAT", name: "Header states" });
      const issue = await createIssue({ project: "STAT", title: "Agent row header actions" });
      const actor = { actor: { id: SESSION, kind: "session" as const }, as: "agent" as const };
      await createAsk(issue.key, { question: "Header question waiting on you" }, actor);
      const answered = await createAsk(
        issue.key,
        { question: "Header question waiting on agent" },
        actor
      );
      await createComment(issue.key, {
        ask_id: answered.id,
        body: "Please check the original order.",
      });
      await seedUnreadReply(SESSION, "Header unread reply.");
      await createComment(issue.key, { body: "Agent row activity." }, actor);
      await setSessionState(SESSION, "unresponsive");
      await setSessionLastSeen(SESSION, now - 600_000);
      const copied = await recordClipboard(page);
      const scheme = process.env.DISPATCH_ROW_SCHEME ?? "light";
      if (scheme !== "light" && scheme !== "dark")
        throw new Error(`Unknown DISPATCH_ROW_SCHEME: ${scheme}`);
      await page.emulateMedia({ colorScheme: scheme });
      await page.clock.setFixedTime(now);
      await openAgents(page);
      const root = agentRow(page, SESSION);
      await expect(root, `${AGENT_ROW_KEY} idle ${width}px: live registry row`).toBeVisible();
      const title = root.getByRole("heading", { name: AGENT, level: 2 });
      const firstControl = root.getByRole("checkbox", { name: `Select ${AGENT} for broadcast` });
      const toggle = root.locator("[data-agent-toggle]");
      const live = root.getByRole("link", {
        name: `Open live conversation with ${AGENT}`,
        exact: true,
      });
      const copyID = root.getByRole("button", { name: `Copy session ID ${SESSION}`, exact: true });
      const copyTitle = root.getByRole("button", {
        name: `Copy session title ${AGENT}`,
        exact: true,
      });
      const machine = root.getByRole("link", { name: "header-host", exact: true });
      const roleToggle = root.locator('[data-layout-group="roles"] [data-layout-more]');
      const unread = root.getByRole("button", { name: `New reply 1 from ${AGENT}`, exact: true });
      const needs = root.getByRole("link", { name: "Needs you 1", exact: true });
      const waiting = root.getByRole("link", { name: "Waiting on agent 1", exact: true });
      const pin = root.locator("[data-agent-pin] button");
      const stateMark = root.locator(`[data-agent-name="${SESSION}"] [role="img"]`).first();
      const liveness = root.getByTestId("agent-unresponsive");
      const activity = root.locator(":scope > div").first().locator("time").last();
      await expect(liveness).toContainText("Unresponsive");
      await expect(stateMark).toHaveAccessibleName("Unresponsive");
      await expect(unread).toBeVisible();
      await expect(needs).toBeVisible();
      await expect(waiting).toBeVisible();
      await expect(roleToggle).toHaveAccessibleName("+1, show all 11 roles");
      await expect(live).toHaveAttribute("href", `/agents/${SESSION}/live`);
      await expect(machine).toHaveAttribute("href", "/machines/header-host");
      await expect(needs).toHaveAttribute("href", `/?agent=${SESSION}`);
      await expect(waiting).toHaveAttribute("href", `/?agent=${SESSION}&assignee=everyone`);
      const fields: HeaderField[] = [
        { id: "selection", place: "actions", locator: firstControl },
        { id: "live-state", place: "issue", locator: stateMark },
        { id: "name", place: "issue", locator: title },
        { id: "name-toggle", place: "issue", locator: toggle },
        { id: "live-link", place: "issue", locator: live },
        { id: "copy-id", place: "actions", locator: copyID },
        { id: "copy-title", place: "actions", locator: copyTitle },
        {
          id: "machine-and-directory",
          place: "content",
          locator: root.locator("[data-agent-dir]"),
          expected:
            width < 768 ? "header-host · /workspaces/header-agent" : "header-host · header-agent",
        },
        { id: "machine-link", place: "content", locator: machine, expected: "header-host" },
        ...roles.slice(0, 10).map(
          (role, index): HeaderField => ({
            id: index === 0 ? "role" : `role-${index + 1}`,
            place: "content",
            locator: root.getByText(role, { exact: true }),
            expected: role,
          })
        ),
        {
          id: "role-disclosure",
          place: "content",
          locator: roleToggle,
          expected: /^(?:\+1|Show fewer)$/u,
        },
        { id: "unresponsive", place: "status", locator: liveness },
        { id: "last-seen", place: "status", locator: liveness.locator("time") },
        { id: "activity", place: "time", locator: activity },
        { id: "unread", place: "status", locator: unread },
        { id: "needs-you", place: "status", locator: needs },
        { id: "waiting-on-agent", place: "status", locator: waiting },
        { id: "pin", place: "actions", locator: pin },
      ];
      const originalHeader = root.locator(":scope > div").first();
      const base: HeaderSurface = { root, header: originalHeader, title, firstControl, fields };
      const activityAt = await activity.getAttribute("datetime");
      if (activityAt === null) throw new Error("AgentRow's seeded activity has no actual datetime");
      const aliases = {
        [activityAt]: "{agent-last-activity}",
        [new Date(now - 600_000).toISOString()]: "{agent-last-seen}",
      };
      if (mode === "base") return { ...base, base, aliases };
      await expect(root, `AgentRow ${width}px: actual ${scheme} surface paint`).toHaveCSS(
        "background-color",
        scheme === "dark" ? "rgb(15, 23, 43)" : "rgb(250, 250, 249)"
      );
      const header = root.locator(":scope > .design-row-frame > .design-row");
      const surface: HeaderSurface = { root, header, title, firstControl, fields };
      const changes = pendingWrites(page);
      const nativeControls = [
        firstControl,
        stateMark,
        toggle,
        live,
        copyID,
        copyTitle,
        machine,
        roleToggle,
        liveness,
        liveness.locator("time"),
        activity,
        unread,
        needs,
        waiting,
        pin,
      ];
      const walk = async (state: string) => {
        await firstControl.focus();
        for (let index = 0; index < nativeControls.length; index++) {
          const control = nativeControls[index];
          if (control === undefined) throw new Error("Missing original AgentRow control");
          if (index > 0) await page.keyboard.press("Tab");
          await expect(
            control,
            `AgentRow ${state} ${width}px: native control ${index}`
          ).toBeFocused();
          await expect(control).toBeInViewport();
          expect(
            await control.evaluate((element) => {
              const box = element.getBoundingClientRect();
              const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
              return hit !== null && (hit === element || element.contains(hit));
            }),
            `AgentRow ${state} ${width}px: focused control ${index} is not obscured`
          ).toBe(true);
        }
        for (let index = nativeControls.length - 2; index >= 0; index--) {
          await page.keyboard.press("Shift+Tab");
          await expect(nativeControls[index] as Locator).toBeFocused();
        }
        console.log(
          `AgentRow v74 new-target pair: selection -> live-state mark -> name (${scheme} ${state} ${width}px)`
        );
        console.log(
          `AgentRow v74 new-target pair: role disclosure -> unresponsive note -> last seen -> last activity -> unread (${scheme} ${state} ${width}px)`
        );
      };
      const fault = process.env.DISPATCH_ROW_FRAGMENT_FAULT;
      if (
        fault !== undefined &&
        !["copy-outside", "copy-overlap", "field-owner", "field-overlap"].includes(fault)
      ) {
        throw new Error(`Unknown DISPATCH_ROW_FRAGMENT_FAULT: ${fault}`);
      }
      return {
        ...surface,
        base,
        aliases,
        assertState: async (state) => {
          await walk(state);
          if (state === "idle" && fault !== undefined) {
            await header.evaluate((header, fault) => {
              const copy = header.querySelector<HTMLElement>('[data-row-fragment="copy-id"]');
              const title = header.querySelector<HTMLElement>('[data-row-fragment="copy-title"]');
              const activity = header.querySelector<HTMLElement>(
                '[data-row-fragment="activity"] time'
              );
              const counts = header.querySelector<HTMLElement>('[data-row-fragment="counts"]');
              if (!copy || !title || !activity || !counts)
                throw new Error("Missing real AgentRow fault target");
              if (fault === "copy-outside") copy.style.gridColumn = "1";
              if (fault === "copy-overlap")
                title.style.gridColumn = getComputedStyle(copy).gridColumn;
              if (fault === "field-owner") counts.append(activity);
              if (fault === "field-overlap") {
                const from = activity.getBoundingClientRect();
                const to = copy.getBoundingClientRect();
                activity.style.transform = `translate(${to.x - from.x}px, ${to.y - from.y}px)`;
              }
            }, fault);
          }
        },
        write: {
          completion: "mounted",
          pattern: `**/me/agents/${SESSION}/state`,
          method: "PUT",
          start: async () => {
            await pin.focus();
            await page.keyboard.press("Enter");
          },
          pending: async () => {
            await expect(pin).toHaveAccessibleName(`Unpin ${AGENT}`);
            await expect(pin).toHaveAttribute("aria-pressed", "true");
            await expect(changes).toContainText("Saving 1 change…");
          },
          failed: async () => {
            await expect(changes).toContainText("foundation header write refused");
            await expect(pin).toHaveAccessibleName(`Pin ${AGENT}`);
            await expect(pin).toHaveAttribute("aria-pressed", "false");
          },
          retry: () => changes.getByRole("button", { name: "Retry", exact: true }).click(),
          done: async () => {
            await expect
              .poll(async () => (await getAgentStates())[SESSION]?.pinned_at)
              .toBeTruthy();
            await expect(pin).toHaveAccessibleName(`Unpin ${AGENT}`);
            await expect(changes).toHaveCount(0);
          },
        },
        exercise: async () => {
          for (const [control, value] of [
            [copyID, SESSION],
            [copyTitle, AGENT],
          ] as const) {
            await control.focus();
            await page.keyboard.press("Enter");
            await expect.poll(copied).toContain(value);
          }
          await expect(root.locator("[data-copy-status]")).toHaveCount(0);
          await roleToggle.focus();
          await page.keyboard.press("Enter");
          await expect(root.getByText("role-11", { exact: true })).toBeVisible();
          await readHeaderSurface(
            {
              ...surface,
              fields: [
                ...fields,
                {
                  id: "role-11",
                  place: "content",
                  locator: root.getByText("role-11", { exact: true }),
                  expected: "role-11",
                },
              ],
            },
            `AgentRow disclosed roles ${width}px`
          );
          await page.keyboard.press("Enter");
          await expect(root.getByText("role-11", { exact: true })).toHaveCount(0);
          await firstControl.focus();
          await page.keyboard.press("Space");
          await expect(firstControl).toBeChecked();
          await page.keyboard.press("Space");
          await expect(firstControl).not.toBeChecked();
          await unread.focus();
          await page.keyboard.press("Enter");
          await expect(toggle).toHaveAttribute("aria-expanded", "true");
          const editor = root.getByRole("textbox", { name: "Comment", exact: true });
          await editor.fill("Retained AgentRow draft");
          const retained = await editor.elementHandle();
          if (retained === null) throw new Error("AgentRow's opened composer did not mount");
          await toggle.focus();
          await page.keyboard.press("Enter");
          await expect(editor).toBeHidden();
          expect(
            await retained.evaluate((element) => element.isConnected),
            "AgentRow's collapsed composer retains the same mounted editor"
          ).toBe(true);
          await expect(root.locator("[data-agent-dir]")).toBeVisible();
          await expect(root.getByText("reviewer", { exact: true })).toBeVisible();
          await page.keyboard.press("Enter");
          await expect(editor).toHaveValue("Retained AgentRow draft");
          expect(await editor.evaluate((element, retained) => element === retained, retained)).toBe(
            true
          );
          await retained.dispose();
          await toggle.press("Enter");
          await pin.focus();
          await page.keyboard.press("Enter");
          await expect
            .poll(async () => (await getAgentStates())[SESSION]?.pinned_at ?? null)
            .toBeNull();
          await expect(pin).toHaveAccessibleName(`Pin ${AGENT}`);
          for (const [link, path] of [
            [needs, `/?agent=${SESSION}`],
            [waiting, `/?agent=${SESSION}&assignee=everyone`],
            [machine, "/machines/header-host"],
            [live, `/agents/${SESSION}/live`],
          ] as const) {
            await link.focus();
            await page.keyboard.press("Enter");
            await expect(page).toHaveURL(
              new RegExp(`${path.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&")}(?:&item=[^&]+)?$`, "u")
            );
            await page.goBack();
            await expect(toggle).toBeVisible();
          }
        },
      };
    },
  },
  {
    key: RECIPIENT_KEY,
    completion: { mode: "mounted", anchor: RECIPIENT_KEY },
    variantIds: ["failed-delivery", "answered-thread"],
    async mount(page, width, mode) {
      const { sent, recipient } = await broadcast(true);
      await page.goto(`/agents/broadcasts/${sent.id}`);
      const root = page.getByRole("article", { name: AGENT, exact: true });
      const title = root.getByRole("heading", { level: 3, name: AGENT });
      await expect(title, `${RECIPIENT_KEY} idle ${width}px: recorded recipient`).toBeVisible();
      await expect(root.getByText(/^Failed:/u)).toBeVisible();
      const firstControl = title.getByRole("link").first();
      const fields = [{ id: "recipient", place: "who" as const, locator: title }];
      const base: HeaderSurface = { root, header: title, title, firstControl, fields };
      if (mode === "base") return { ...base, base };
      const header = root.locator(":scope > .design-row-frame > .design-row");
      const failedAttempt = (await getBroadcast(sent.id)).recipients?.[0]?.message.deliveries?.at(
        -1
      );
      if (failedAttempt?.error == null)
        throw new Error("The seeded failed broadcast has no saved cause");
      await expect(root.locator(":scope > .design-row-frame > p")).toContainText(
        failedAttempt.error
      );
      const failedReading = await readHeaderSurface(
        {
          root,
          header,
          title,
          firstControl,
          fields: [
            { id: "recipient", place: "who", locator: title, expected: AGENT },
            {
              id: "delivery",
              place: "content",
              locator: root.locator(":scope > .design-row-frame > p"),
              expected: FAILED_DELIVERY_WORDS,
            },
            {
              id: "retry",
              place: "content",
              locator: root.getByRole("button", { name: "Retry", exact: true }),
              expected: "Retry",
            },
            {
              id: "use-btw",
              place: "content",
              locator: root.getByRole("button", { name: "Use BTW instead", exact: true }),
              expected: "Use BTW instead",
            },
            {
              id: "use-steer",
              place: "content",
              locator: root.getByRole("button", { name: "Use Send instead", exact: true }),
              expected: "Use Send instead",
            },
          ],
        },
        `${RECIPIENT_KEY} failed delivery ${width}px`
      );
      const answered = await createBroadcast({
        body: BODY,
        delivery: "aside",
        session_ids: [SESSION],
      });
      const answeredRecipient = answered.recipients?.[0];
      if (answeredRecipient === undefined)
        throw new Error("The answered broadcast has no recipient");
      await expect
        .poll(
          async () =>
            (await getBroadcast(answered.id)).recipients?.[0]?.message.deliveries?.at(-1)?.state
        )
        .toBe("sent");
      await replyToMessageDelivery(
        answeredRecipient.message.id,
        { attempt: 1, body: "The recipient keeps its dated answer." },
        { id: SESSION, kind: "session" }
      );
      const savedReply = (await getBroadcast(answered.id)).recipients?.[0]?.replies?.[0];
      if (savedReply === undefined) throw new Error("The broadcast answer was not stored");
      await page.clock.setFixedTime(new Date());
      await page.goto(`/agents/broadcasts/${answered.id}`);
      const answeredHeader = root.locator(":scope > .design-row-frame > .design-row");
      const reply = root
        .locator(":scope > div")
        .filter({ has: page.locator(".dispatch-markdown") });
      await expect(reply).toHaveCount(1);
      await expect(reply.locator("time")).toHaveAttribute("datetime", savedReply.created_at);
      const answeredReading = await readHeaderSurface(
        {
          root,
          header: answeredHeader,
          title,
          firstControl,
          fields: [
            { id: "recipient", place: "who", locator: title, expected: AGENT },
            {
              id: "delivery",
              place: "content",
              locator: root.locator(":scope > .design-row-frame > p"),
              expected: `Answered by ${AGENT}`,
            },
            {
              id: "reply-author",
              place: "content",
              locator: reply.locator(`[data-agent-name="${SESSION}"]`),
              expected: AGENT,
            },
            {
              id: "reply-at",
              place: "content",
              locator: reply.locator("time"),
              expected: "just now",
            },
            {
              id: "reply",
              place: "content",
              locator: reply.locator(".dispatch-markdown p").first(),
              expected: "The recipient keeps its dated answer.",
            },
          ],
        },
        `${RECIPIENT_KEY} answered thread ${width}px`
      );
      await page.goto(`/agents/broadcasts/${sent.id}`);
      await expect(root.getByText(/^Failed:/u)).toBeVisible();
      return {
        root,
        header,
        title,
        firstControl,
        fields,
        base,
        variants: [
          { id: "failed-delivery", reading: failedReading },
          {
            id: "answered-thread",
            reading: answeredReading,
            aliases: { [savedReply.created_at]: "{reply-created-at}" },
          },
        ],
        write: retryDelivery(page, root, recipient.message.id, async () => {
          await expect
            .poll(
              async () =>
                (await getBroadcast(sent.id)).recipients?.[0]?.message.deliveries?.at(-1)?.state
            )
            .toBe("sent");
          await expect(root.getByText(`Sent to ${AGENT} (Aside)`, { exact: true })).toBeVisible();
          await expect(pendingWrites(page)).toHaveCount(0);
        }),
      };
    },
  },
  {
    key: "features/agents/BroadcastPage.tsx::BroadcastPage",
    async mount(page, width, mode) {
      const { sent } = await broadcast(false);
      await page.goto(`/agents/broadcasts/${sent.id}`);
      const root = page.getByRole("region", { name: "Broadcast", exact: true });
      const title = root.getByRole("heading", { name: "Broadcast to 1 agent", level: 1 });
      await expect(title, `BroadcastPage idle ${width}px: stored broadcast`).toBeVisible();
      const firstControl = root
        .locator(".dispatch-markdown")
        .getByRole("link", { name: "sender's page" });
      const originalHeader = root.locator(":scope > header > p");
      const base: HeaderSurface = {
        root,
        header: originalHeader,
        title,
        firstControl,
        fields: [
          {
            id: "mode",
            place: "kind",
            locator: originalHeader.getByText("Aside", { exact: true }),
          },
          { id: "sender", place: "who", locator: originalHeader, text: "own" },
          { id: "sent-at", place: "time", locator: originalHeader.locator("time") },
          {
            id: "answered",
            place: "status",
            locator: originalHeader.getByText("0 of 1 answered", { exact: true }),
          },
        ],
      };
      const aliases = { [sent.created_at]: "{broadcast-created-at}" };
      if (mode === "base") return { ...base, base, aliases };
      const header = root.locator(":scope > header .design-row");
      return {
        root,
        header,
        title,
        firstControl,
        base,
        aliases,
        fields: [
          { id: "mode", place: "kind", locator: header.getByText("Aside", { exact: true }) },
          {
            id: "sender",
            place: "who",
            locator: header
              .locator('[data-row-part="attribution"] > span')
              .filter({ hasText: /^alice$/u }),
          },
          { id: "sent-at", place: "time", locator: header.locator("time") },
          {
            id: "answered",
            place: "status",
            locator: header.getByText("0 of 1 answered", { exact: true }),
          },
        ],
      };
    },
  },
  {
    key: "features/agents/BroadcastsPage.tsx::BroadcastsPage",
    async mount(page, width, mode) {
      const { sent } = await broadcast(false);
      await page.goto("/agents/broadcasts");
      const region = page.getByRole("region", { name: "Broadcasts", exact: true });
      const firstControl = region.locator(`a[href="/agents/broadcasts/${sent.id}"]`);
      const root = region.getByRole("listitem").filter({
        has: page.locator(`a[href="/agents/broadcasts/${sent.id}"]`),
      });
      await expect(
        firstControl,
        `BroadcastsPage idle ${width}px: original summary link name`
      ).toHaveAccessibleName(/^Aside .+ 0 of 1 answered Read the sender's page\.$/u);
      const title = root.locator("[data-markdown-preview]");
      await expect(title, `BroadcastsPage idle ${width}px: real summary`).toContainText(
        "Read the sender's page."
      );
      const originalHeader = root;
      const base: HeaderSurface = {
        root,
        header: originalHeader,
        title,
        firstControl,
        fields: [
          { id: "sender", place: "who", locator: root.locator(":scope > p") },
          { id: "mode", place: "kind", locator: firstControl.getByText("Aside", { exact: true }) },
          { id: "sent-at", place: "time", locator: firstControl.locator("time") },
          {
            id: "answered",
            place: "status",
            locator: firstControl.getByText("0 of 1 answered", { exact: true }),
          },
          { id: "body", place: "issue", locator: title },
        ],
      };
      const aliases = { [sent.created_at]: "{broadcast-created-at}" };
      if (mode === "base") return { ...base, base, aliases };
      const header = root.locator(":scope > .design-row-frame");
      return {
        root,
        header,
        title,
        firstControl,
        base,
        aliases,
        fields: [
          {
            id: "sender",
            place: "who",
            locator: header
              .locator(':scope > .design-row > [data-row-part="attribution"] > span')
              .first(),
          },
          { id: "mode", place: "kind", locator: header.getByText("Aside", { exact: true }) },
          { id: "sent-at", place: "time", locator: header.locator("time") },
          {
            id: "answered",
            place: "status",
            locator: header.getByText("0 of 1 answered", { exact: true }),
          },
          { id: "body", place: "issue", locator: title },
        ],
      };
    },
  },
  {
    key: "features/delivery/SessionGroupsEditor.tsx::GroupCard",
    completion: { mode: "mounted", anchor: "features/delivery/SessionGroupsEditor.tsx::GroupCard" },
    baseKeys: [],
    async mount(page, width) {
      await seedSessionGroupsFixture();
      await page.goto("/delivery?mode=list");
      const original = `Header crew at ${width}`;
      const renamed = `${original}, renamed`;
      const { card, editor, id } = await createSessionGroup(page, original);
      const inputId = await card
        .getByRole("textbox", { name: "Name", exact: true })
        .getAttribute("id");
      if (inputId === null) throw new Error("The group name field has no native identity");
      const root = editor.locator("fieldset").filter({ has: page.locator(`[id="${inputId}"]`) });
      const name = root.getByRole("textbox", { name: "Name", exact: true });
      const rename = root.getByRole("button", { name: "Rename", exact: true });
      const removeMember = root.getByRole("button", {
        name: "Remove Planner, first run",
        exact: true,
      });
      const add = root.getByRole("button", { name: "Add selected", exact: true });
      const removeGroup = root.getByRole("button", { name: "Delete group", exact: true });
      await expect(rename).toHaveAttribute("aria-disabled", "true");
      await expect(add).toHaveAttribute("aria-disabled", "true");
      const nativeName = await name.elementHandle();
      const nativeRename = await rename.elementHandle();
      if (nativeName === null || nativeRename === null)
        throw new Error("The real group title or Rename did not mount");
      await name.fill(renamed);
      await name.focus();
      await page.keyboard.press("Tab");
      await expect(
        rename,
        "The real Name input precedes Rename in native focus order"
      ).toBeFocused();
      const header = root.locator(":scope > .design-row-frame > .design-row");
      let saved: Promise<Response> | undefined;
      return {
        root,
        header,
        title: name,
        firstControl: name,
        fields: [
          { id: "name", place: "issue", locator: name, text: "value", expected: renamed },
          { id: "rename", place: "actions", locator: rename, expected: "Rename" },
          {
            id: "member",
            place: "who",
            locator: header.locator('[data-row-part="attribution"] [data-tone]'),
            expected: "Planner, first run",
          },
          { id: "add-selected", place: "content", locator: add, expected: "Add selected" },
          { id: "delete-group", place: "content", locator: removeGroup, expected: "Delete group" },
        ],
        assertState: async (state) => {
          expect(
            await name.evaluate((node, original) => node === original, nativeName),
            `GroupCard ${state}: native title is retained`
          ).toBe(true);
          expect(
            await rename.evaluate((node, original) => node === original, nativeRename),
            `GroupCard ${state}: native Rename is retained`
          ).toBe(true);
          await expect(name).toHaveValue(renamed);
          await expect(removeMember).toHaveAccessibleName("Remove Planner, first run");
        },
        write: {
          completion: "mounted",
          pattern: `**/api/v1/delivery/session-groups/${id}`,
          method: "PATCH",
          start: async () => {
            await rename.focus();
            await page.keyboard.press("Enter");
          },
          pending: async () => {
            for (const button of [rename, removeMember, add, removeGroup]) {
              await expect(button).toHaveAttribute("aria-disabled", "true");
            }
            await expect(rename).toBeFocused();
            await expect(root).toHaveAttribute("aria-label", original);
          },
          failed: async () => {
            await expect(editor.getByRole("alert")).toContainText(
              "foundation header write refused"
            );
            await expect(root.getByRole("alert")).toHaveCount(0);
            await expect(root).toHaveAttribute("aria-label", original);
            await expect(rename).not.toHaveAttribute("aria-disabled", "true");
            await expect(rename).toBeFocused();
          },
          retry: async () => {
            saved = page.waitForResponse(
              (response) =>
                response.request().method() === "PATCH" &&
                response.url().endsWith(`/api/v1/delivery/session-groups/${id}`)
            );
            await rename.focus();
            await page.keyboard.press("Enter");
          },
          done: async () => {
            await expect(root).toHaveAttribute("aria-label", renamed);
            await expect(rename).toHaveAttribute("aria-disabled", "true");
            await expect(removeGroup).not.toHaveAttribute("aria-disabled", "true");
            await expect(rename).toBeFocused();
            await expect(editor.getByRole("alert")).toHaveCount(0);
            if (saved === undefined) throw new Error("The group rename has no retry response");
            const response = await saved;
            expect(response.ok(), "The retry saves this actual group").toBe(true);
            expect(await response.json()).toMatchObject({
              id,
              name: renamed,
              sessions: ["e2e-planner-1"],
            });
          },
        },
        exercise: async () => {
          await name.fill(" ");
          await expect(rename).toHaveAttribute("aria-disabled", "true");
          await rename.focus();
          await page.keyboard.press("Enter");
          await expect(root).toHaveAttribute("aria-label", renamed);
          await expect(name).toHaveValue(" ");
          await name.fill(renamed);
          await nativeName.dispose();
          await nativeRename.dispose();
        },
      };
    },
  },
  {
    key: "features/machines/MachinePage.tsx::ServerPart",
    baseKeys: [],
    async mount(page, width) {
      await seedDrawnMachine(Date.now());
      await openMachine(page, DRAW_HOST);
      const root = page
        .getByTestId("machine-server")
        .filter({ has: page.getByRole("heading", { name: PERSON_SOCKET, exact: true, level: 2 }) });
      const title = root.getByRole("heading", { name: PERSON_SOCKET, exact: true, level: 2 });
      await expect(title, `ServerPart idle ${width}px: reported tmux server`).toBeVisible();
      const header = root.locator(":scope > .design-row-frame > .design-row");
      return {
        root,
        header,
        title,
        firstControl: root.getByTestId("window-pick").first(),
        fields: [
          { id: "socket", place: "issue", locator: title, expected: PERSON_SOCKET },
          {
            id: "windows-note",
            place: "content",
            locator: root.getByTestId("machine-windows-with-agents"),
            expected:
              "This server shows only the windows that hold an agent: a window with no agent reports nothing.",
          },
          {
            id: "agents-window",
            place: "content",
            locator: root.getByTestId("window-pick").filter({ hasText: "main:1 agents" }),
            expected: "main:1 agents",
          },
          {
            id: "builds-window",
            place: "content",
            locator: root.getByTestId("window-pick").filter({ hasText: "main:2 builds" }),
            expected: "main:2 builds",
          },
        ],
        exercise: async () => {
          const agents = root.getByTestId("window-pick").filter({ hasText: "main:1 agents" });
          const builds = root.getByTestId("window-pick").filter({ hasText: "main:2 builds" });
          await expect(agents).toHaveAttribute("data-picked", "true");
          await builds.focus();
          await page.keyboard.press("Enter");
          await expect(builds).toHaveAttribute("data-picked", "true");
          await expect(agents).toHaveAttribute("data-picked", "false");
          await agents.focus();
          await page.keyboard.press("Enter");
          await expect(agents).toHaveAttribute("data-picked", "true");
        },
      };
    },
  },
  {
    key: "features/machines/ui/MachineList.tsx::MachineList",
    baseKeys: [],
    async mount(page, width) {
      await seedDrawnMachine(Date.now());
      await page.goto("/machines");
      const root = page
        .getByTestId("machine-row")
        .filter({ has: page.getByRole("link", { name: new RegExp(DRAW_HOST, "u") }) });
      const firstControl = root.getByRole("link");
      await expect(firstControl, `MachineList idle ${width}px: reported machine`).toContainText(
        DRAW_HOST
      );
      const header = root.locator(".design-row");
      return {
        root,
        header,
        title: header.locator('[data-row-part="words"]'),
        firstControl,
        fields: [
          { id: "host", place: "issue", locator: header.locator('[data-row-part="words"]') },
          { id: "sessions", place: "status", locator: header.locator('[data-row-part="status"]') },
        ],
      };
    },
  },
  {
    key: "features/people/PersonPage.tsx::PersonPage",
    baseKeys: [],
    async mount(page, width) {
      await createProject({ key: "STAT", name: "Header states" });
      const issue = await createIssue({ project: "STAT", title: "Person header record" });
      const comment = await createComment(issue.key, { body: "A real authored record." });
      await page.goto("/people/alice");
      const firstControl = page
        .getByRole("list", { name: "Person nodes" })
        .getByRole("link", { name: "Open", exact: true })
        .and(page.locator(`a[href="/issues/${issue.key}/comments/${comment.id}"]`));
      const root = page
        .getByRole("list", { name: "Person nodes" })
        .getByRole("listitem")
        .filter({
          has: page.locator(`a[href="/issues/${issue.key}/comments/${comment.id}"]`),
        });
      const title = root.locator("[data-markdown-preview]");
      await expect(title, `PersonPage idle ${width}px: stored authored comment`).toHaveText(
        "A real authored record."
      );
      const header = root.locator(".design-row");
      return {
        root,
        header,
        title,
        firstControl,
        fields: [
          { id: "created-at", place: "time", locator: header.locator("time") },
          { id: "kind", place: "kind", locator: header.getByText("comment", { exact: true }) },
          {
            id: "relation",
            place: "status",
            locator: header.getByText("Authored", { exact: true }),
          },
          { id: "title", place: "issue", locator: title },
          { id: "open", place: "actions", locator: firstControl },
        ],
        aliases: { [comment.created_at]: "{comment-created-at}" },
      };
    },
  },
];
