/** @stack real Dispatch delivers asks and the worker applies each waiting snapshot. */
import { expect, type Page, type Worker } from "@playwright/test";
import { createAsk, createIssue, createProject, devSignInPath } from "./api";
import type { PushPlaintext } from "./fake-push";
import {
  alice,
  deliver,
  deliverRaw,
  deliverShown,
  newSubscription,
  notifications,
  optInOnDevice,
  pushFor,
  question,
  received,
  registered,
  settings,
  ship,
  signInAt,
  stubSubscribe,
  tags,
  title,
} from "./push-browser-fixture";
import { type PushRig, pushTest } from "./push-rig";
import { navigateInApp } from "./sends";

pushTest.use({ channel: "chromium" });

pushTest.skip(Boolean(process.env.PLAYWRIGHT_BASE_URL), "this row starts its own keyed server");

pushTest("acceptance: two waiting asks delivered out of order", async ({ browser, rig }) => {
  const context = await signInAt(browser, rig.origin);
  try {
    const agent = { as: "agent", baseUrl: rig.origin } as const;
    await context.grantPermissions(["notifications"], { origin: rig.origin });
    await stubSubscribe(context, await newSubscription(rig.push));
    const page = await context.newPage();
    await page.goto(`${rig.origin}${settings}`);
    const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
    await expect(toggle).not.toBeChecked();
    await toggle.click();
    await expect(toggle).toBeChecked();
    const worker = await registered(page);
    await createProject({ key: "PUSH", name: "Push acceptance", default_assignee: alice }, agent);
    const issue = await createIssue({ project: "PUSH", title }, agent);
    const options = [{ label: ship }, { label: "Wait" }];
    const first = await createAsk(issue.key, { question, options }, agent);
    const older = (await pushFor(rig, first.id)).plaintext;
    const second = await createAsk(
      issue.key,
      { question: "Can we ship the second update?", options },
      agent
    );
    const newer = (await pushFor(rig, second.id)).plaintext;
    expect(
      (await received(rig.push)).map((entry) => entry.plaintext.notification.data.ask_id)
    ).toEqual([first.id, second.id]);

    await deliverRaw(worker, newer);
    expect(await tags(worker)).toEqual([`ask-${second.id}`]);
    await deliverRaw(worker, older);
    expect(await tags(worker)).toEqual([`ask-${first.id}`, `ask-${second.id}`].sort());
    expect(older.notification.data.as_of).toMatch(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/);
    expect(Date.parse(older.notification.data.as_of)).toBeLessThan(
      Date.parse(newer.notification.data.as_of)
    );
  } finally {
    await context.close();
  }
});

const formerReaderTitle = "Harbor gate inspection";
const formerReaderQuestion = "Can the yellow crane be moved this morning?";
const nextLogin = "bob";

function legacyProposal({ data }: PushPlaintext["notification"]) {
  const { title, body, ...routing } = data;
  return { title, body, navigate: data.navigate, tag: `ask-${data.ask_id}`, data: routing };
}

async function bufferAliceNotice(rig: PushRig) {
  const agent = { as: "agent", baseUrl: rig.origin } as const;
  await createProject({ key: "VAULT", name: "Vault", default_assignee: alice }, agent);
  const issue = await createIssue({ project: "VAULT", title: formerReaderTitle }, agent);
  const ask = await createAsk(issue.key, { question: formerReaderQuestion }, agent);
  const { plaintext } = await pushFor(rig, ask.id);
  expect(plaintext.notification.data).toMatchObject({
    ask_id: ask.id,
    body: formerReaderQuestion,
    recipient_login: alice,
    title: `${issue.key}: ${formerReaderTitle}`,
  });
  return { issue, plaintext };
}

async function openSettingsAsBob(page: Page, origin: string) {
  const nextSession = await page.context().request.get(`${origin}${devSignInPath(nextLogin)}`, {
    maxRedirects: 0,
  });
  expect(nextSession.status(), await nextSession.text()).toBe(302);
  const identity = page.waitForResponse(
    (response) =>
      response.request().method() === "GET" &&
      new URL(response.url()).pathname === "/auth/whoami" &&
      response.status() === 200
  );
  await page.goto(`${origin}${settings}`);
  expect(await (await identity).json()).toMatchObject({ login: nextLogin });
  const toggle = page.getByRole("checkbox", { name: "Notify me on this device" });
  await expect(toggle).toBeEnabled();
  await expect(toggle).not.toBeChecked();
}

// SLOW(>=2s): Replay native notices after a confirmed account change and new enrollment.
pushTest(
  "a buffered notice for the former reader stays hidden after another login enrolls",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      const agent = { as: "agent", baseUrl: rig.origin } as const;
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await stubSubscribe(context, await newSubscription(rig.push));
      await context.addInitScript(() => {
        navigator.setAppBadge = async (count) => {
          sessionStorage.setItem("test-native-inbox-badge", String(count));
        };
        navigator.clearAppBadge = async () => {
          sessionStorage.removeItem("test-native-inbox-badge");
        };
      });
      const page = await context.newPage();
      let inboxCleanupUnavailable = false;
      const nativeBadge = () =>
        page.evaluate(() => sessionStorage.getItem("test-native-inbox-badge"));
      let nextCountUnavailable = false;
      let refusedCountRequests = 0;
      await page.route(
        ({ pathname, searchParams }) =>
          pathname === "/api/v2/me/inbox" && searchParams.get("shape") === "counts",
        async (route) => {
          if (!nextCountUnavailable) return route.fallback();
          refusedCountRequests += 1;
          await route.fulfill({ json: { error: "Inbox count is unavailable" }, status: 503 });
        }
      );
      await page.route(
        ({ pathname }) => pathname === "/api/v1/inbox",
        (route) =>
          inboxCleanupUnavailable && route.request().method() === "GET"
            ? route.fulfill({ json: { error: "Finished-ask cleanup is unavailable" }, status: 503 })
            : route.fallback()
      );
      await page.goto(`${rig.origin}${settings}`);
      await optInOnDevice(page);
      const previousWorker = await registered(page);

      const { issue: privateIssue, plaintext: old } = await bufferAliceNotice(rig);
      const oldTag = `ask-${old.notification.data.ask_id}`;
      await deliverRaw(previousWorker, old);
      expect(await notifications(previousWorker)).toEqual(
        expect.arrayContaining([
          expect.objectContaining({
            tag: oldTag,
            title: `${privateIssue.key}: ${formerReaderTitle}`,
            body: formerReaderQuestion,
          }),
        ])
      );
      await navigateInApp(page, "/");
      const inbox = page.getByTestId("inbox-list");
      await expect(inbox).toContainText(formerReaderQuestion);
      await expect.poll(nativeBadge).toBe("1");

      inboxCleanupUnavailable = true;
      nextCountUnavailable = true;
      await rig.sql("update projects set visibility = 'private' where key = 'VAULT'");
      expect(await tags(previousWorker)).toContain(oldTag);
      await openSettingsAsBob(page, rig.origin);
      await expect.poll(() => refusedCountRequests).toBeGreaterThan(0);
      await expect.poll(nativeBadge).toBeNull();
      const denied = await context.request.get(`${rig.origin}/api/v1/issues/${privateIssue.key}`);
      expect(denied.status()).toBe(404);
      await expect
        .poll(
          () =>
            page.evaluate(async () => {
              const registration = await navigator.serviceWorker.getRegistration("/");
              if (registration === undefined) return null;
              return (await registration.getNotifications()).map(({ tag }) => tag);
            }),
          { message: "Alice's shown notice closes before Bob opts in, even without Inbox cleanup" }
        )
        .toEqual([]);
      await navigateInApp(page, "/");
      await expect(inbox).toBeVisible();
      await expect(inbox).not.toContainText(formerReaderQuestion);
      await expect(inbox).not.toContainText(formerReaderTitle);
      await navigateInApp(page, settings);
      nextCountUnavailable = false;
      inboxCleanupUnavailable = false;
      await optInOnDevice(page);
      const worker = await registered(page);
      await expect.poll(() => tags(worker)).not.toContain(oldTag);

      await createProject({ key: "NEXT", name: "Next", default_assignee: nextLogin }, agent);
      const publicIssue = await createIssue({ project: "NEXT", title: "Railway timetable" }, agent);
      const publicAsk = await createAsk(
        publicIssue.key,
        { question: "Can we publish the timetable?" },
        agent
      );
      const next = (await pushFor(rig, publicAsk.id)).plaintext;
      expect(next.notification.data.recipient_login).toBe(nextLogin);
      await leaveAppForSyntheticPushes(page, rig.origin);
      await deliverRaw(worker, next);
      expect(await tags(worker)).toContain(`ask-${publicAsk.id}`);
      await worker.evaluate(() => {
        const { registration } = self as unknown as { registration: ServiceWorkerRegistration };
        const show = registration.showNotification.bind(registration);
        const headings: string[] = [];
        Reflect.set(self, "formerReaderHeadings", headings);
        registration.showNotification = async (heading, options) => {
          headings.push(heading);
          await show(heading, options);
        };
      });
      await deliverRaw(worker, old);
      expect(
        await worker.evaluate(() => Reflect.get(self, "formerReaderHeadings")),
        "the former reader's queued notice must not present"
      ).toEqual([]);
      expect(await tags(worker)).toEqual([`ask-${publicAsk.id}`]);

      const legacy = legacyProposal(old.notification);
      Reflect.deleteProperty(legacy.data, "recipient_login");
      expect(await deliverProposed(worker, legacy)).toEqual([{ body: undefined, silent: true }]);
      expect(await tags(worker)).toContain(`ask-${publicAsk.id}`);
      expect(await tags(worker)).not.toContain(oldTag);
    } finally {
      await context.close();
    }
  }
);

for (const enrolledLogin of [nextLogin, null]) {
  const enrollment = enrolledLogin === null ? "with no local enrollment" : "with Bob enrolled";
  // SLOW(>=2s): Capture Alice's native push and confirm Bob's sign-in before proposing the old notice.
  pushTest(
    `a proposed notice for Alice becomes neutral ${enrollment}`,
    async ({ browser, rig }) => {
      const context = await signInAt(browser, rig.origin);
      try {
        await context.grantPermissions(["notifications"], { origin: rig.origin });
        await stubSubscribe(context, await newSubscription(rig.push));
        const page = await context.newPage();
        await page.goto(`${rig.origin}${settings}`);
        await optInOnDevice(page);
        const { plaintext: old } = await bufferAliceNotice(rig);

        await openSettingsAsBob(page, rig.origin);
        if (enrolledLogin !== null) await optInOnDevice(page);
        const worker = await registered(page);
        await leaveAppForSyntheticPushes(page, rig.origin);
        const recordedLogin = await worker.evaluate(async () => {
          const enrollment = await Reflect.get(self, "dispatchPushLabel").read();
          return enrollment === null ? null : enrollment.login;
        });
        expect(recordedLogin).toBe(enrolledLogin);

        expect(await deliverProposed(worker, legacyProposal(old.notification))).toEqual([
          { body: undefined, silent: true },
        ]);
        expect(await notifications(worker)).toMatchObject([
          { title: "Dispatch", tag: "dispatch-push-refused", body: "" },
        ]);
      } finally {
        await context.close();
      }
    }
  );
}

// SLOW(>=2s): Present a private proposal for the enrolled recipient, then fail the handler's next notification read.
pushTest(
  "a current recipient's proposed notice becomes neutral when its notification read fails",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await stubSubscribe(context, await newSubscription(rig.push));
      const page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      await optInOnDevice(page);
      const worker = await registered(page);
      const agent = { as: "agent", baseUrl: rig.origin } as const;
      await createProject({ key: "VAULT", name: "Vault", default_assignee: alice }, agent);
      const issue = await createIssue({ project: "VAULT", title: formerReaderTitle }, agent);
      const ask = await createAsk(issue.key, { question: formerReaderQuestion }, agent);
      const proposal = {
        title: `${issue.key}: ${formerReaderTitle}`,
        body: formerReaderQuestion,
        navigate: `${rig.origin}/issues/${issue.key}/asks/${ask.id}`,
        tag: `ask-${ask.id}`,
        data: {
          ask_id: ask.id,
          recipient_login: alice,
          waiting: [ask.id],
          complete: true,
          as_of: new Date().toISOString(),
        },
      };
      await leaveAppForSyntheticPushes(page, rig.origin);

      expect(await deliverProposed(worker, proposal)).toMatchObject([
        { body: formerReaderQuestion, silent: false },
      ]);
      expect(await notifications(worker)).toMatchObject([
        {
          title: `${issue.key}: ${formerReaderTitle}`,
          body: formerReaderQuestion,
          tag: proposal.tag,
        },
      ]);
      await worker.evaluate(async (tag) => {
        const { registration } = self as unknown as { registration: ServiceWorkerRegistration };
        for (const shown of await registration.getNotifications({ tag })) shown.close();
      }, proposal.tag);
      await expect.poll(() => tags(worker)).toEqual([]);

      const attempt = await proposedPresentation(worker, proposal, { failNotificationRead: true });
      expect(
        attempt.readFailedAfterShows,
        "the handler read failed before it presented anything"
      ).toBe(0);
      expect(attempt.shown).toEqual([{ body: undefined, silent: true }]);
      expect(attempt.rejection).toBeUndefined();
      expect(await notifications(worker)).toMatchObject([
        { title: "Dispatch", tag: "dispatch-push-refused", body: "" },
      ]);
    } finally {
      await context.close();
    }
  }
);

// SLOW(>=2s): Capture two real pushes, revoke access, and replay the first push with the app closed.
pushTest("a delayed push cannot show a refused issue's words", async ({ browser, rig }) => {
  const context = await signInAt(browser, rig.origin);
  try {
    const agent = { as: "agent", baseUrl: rig.origin } as const;
    await context.grantPermissions(["notifications"], { origin: rig.origin });
    await stubSubscribe(context, await newSubscription(rig.push));
    const page = await context.newPage();
    await page.goto(`${rig.origin}${settings}`);
    await optInOnDevice(page);
    const worker = await registered(page);

    const privateTitle = "Harbor gate inspection";
    const privateQuestion = "Can the yellow crane be moved this morning?";
    const publicTitle = "Railway timetable";
    const publicQuestion = "Can we publish the timetable?";
    const options = [{ label: ship }, { label: "Wait" }];
    const owner = "bob";
    const signInOwner = await fetch(`${rig.origin}${devSignInPath(owner)}`, { redirect: "manual" });
    expect(signInOwner.status, await signInOwner.text()).toBe(302);
    await createProject({ key: "VAULT", name: "Vault", default_assignee: owner }, agent);
    await createProject({ key: "PUSH", name: "Push", default_assignee: alice }, agent);
    const vaultIssue = await createIssue({ project: "VAULT", title: privateTitle }, agent);
    const publicIssue = await createIssue({ project: "PUSH", title: publicTitle }, agent);
    const vaultAsk = await createAsk(
      vaultIssue.key,
      { asked_of: alice, question: privateQuestion, options },
      agent
    );
    const buffered = (await pushFor(rig, vaultAsk.id)).plaintext;
    const publicAsk = await createAsk(
      publicIssue.key,
      { question: publicQuestion, options },
      agent
    );
    const allowed = (await pushFor(rig, publicAsk.id)).plaintext;
    const vaultNotice = {
      tag: `ask-${vaultAsk.id}`,
      title: `${vaultIssue.key}: ${privateTitle}`,
      body: privateQuestion,
    };
    const publicNotice = {
      tag: `ask-${publicAsk.id}`,
      title: `${publicIssue.key}: ${publicTitle}`,
      body: publicQuestion,
    };
    await deliverRaw(worker, buffered);
    await deliverRaw(worker, allowed);
    expect(await notifications(worker)).toEqual(
      expect.arrayContaining([
        expect.objectContaining(vaultNotice),
        expect.objectContaining(publicNotice),
      ])
    );

    await rig.sql("update projects set visibility = 'private' where key = 'VAULT'");
    const path = `/issues/${vaultIssue.key}/conversation`;
    const issueAnswer = () =>
      page.waitForResponse(
        (answer) =>
          answer.request().method() === "GET" &&
          new URL(answer.url()).pathname === `/api/v1/issues/${vaultIssue.key}`
      );
    const refused = issueAnswer();
    await navigateInApp(page, path);
    const denial = await refused;
    expect(denial.status()).toBe(404);
    expect(await denial.json()).toMatchObject({ code: "ISSUE_NOT_FOUND" });
    await expect(page.getByRole("heading", { name: "Issue not found" })).toBeVisible();
    await expect.poll(() => tags(worker)).toEqual([publicNotice.tag]);

    await leaveAppForSyntheticPushes(page, rig.origin);
    await worker.evaluate(() => {
      const { registration } = self as unknown as { registration: ServiceWorkerRegistration };
      const show = registration.showNotification.bind(registration);
      const shown: { title: string; body?: string }[] = [];
      Reflect.set(self, "delayedPushPresentations", shown);
      registration.showNotification = async (title, options) => {
        shown.push({ title, body: options?.body });
        await show(title, options);
      };
    });
    await deliverRaw(worker, buffered);
    expect(await worker.evaluate(() => Reflect.get(self, "delayedPushPresentations"))).toEqual([]);
    expect(await notifications(worker)).toMatchObject([publicNotice]);
    await deliverRaw(worker, allowed);
    expect(await worker.evaluate(() => Reflect.get(self, "delayedPushPresentations"))).toEqual([
      { title: publicNotice.title, body: publicNotice.body },
    ]);
    const vaultProposal = legacyProposal(buffered.notification);
    await worker.evaluate(async ({ title, body, tag, data }) => {
      const { registration } = self as unknown as { registration: ServiceWorkerRegistration };
      const newer = new Date(Date.parse(data.as_of) + 1_000).toISOString();
      await registration.showNotification(title, { body, tag, data: { ...data, as_of: newer } });
    }, vaultProposal);
    expect(await notifications(worker)).toEqual(
      expect.arrayContaining([expect.objectContaining(vaultNotice)])
    );
    const proposed = await deliverProposed(worker, vaultProposal);
    expect(proposed).toEqual([{ body: undefined, silent: true }]);
    await expect.poll(() => tags(worker)).not.toContain(vaultNotice.tag);
    expect(await notifications(worker)).toEqual(
      expect.arrayContaining([
        expect.objectContaining(publicNotice),
        expect.objectContaining({ title: "Dispatch", body: "" }),
      ])
    );

    await rig.sql("update projects set visibility = 'public' where key = 'VAULT'");
    await deliverRaw(worker, buffered);
    expect(await tags(worker)).not.toContain(vaultNotice.tag);

    const restored = issueAnswer();
    await page.goto(`${rig.origin}${path}`);
    const recovery = await restored;
    expect(recovery.status()).toBe(200);
    expect(await recovery.json()).toMatchObject({ key: vaultIssue.key, title: privateTitle });
    await expect(page.getByRole("heading", { exact: true, name: privateTitle })).toBeVisible();
    await expect
      .poll(async () => {
        await deliverRaw(worker, buffered);
        return (await notifications(worker)).find(({ tag }) => tag === vaultNotice.tag);
      })
      .toMatchObject(vaultNotice);
    await leaveAppForSyntheticPushes(page, rig.origin);
    expect(await notifications(worker)).toEqual(
      expect.arrayContaining([expect.objectContaining(publicNotice)])
    );
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): Capture a native send for a legacy ask and replay it against a real artifact refusal.
pushTest(
  "a delayed agent-document push respects a refusal of the artifact ID",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await stubSubscribe(context, await newSubscription(rig.push));
      const page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      await optInOnDevice(page);
      const worker = await registered(page);
      await leaveAppForSyntheticPushes(page, rig.origin);

      const artifactId = "70000000-0000-4000-8000-000000000001";
      const askId = "70000000-0000-4000-8000-000000000002";
      const session = "session-0123456789abcdef";
      const name = "Harbor crane notes.png";
      const question = "Can you check the lifting plan?";
      const owner = "bob";
      const signInOwner = await fetch(`${rig.origin}${devSignInPath(owner)}`, {
        redirect: "manual",
      });
      expect(signInOwner.status, await signInOwner.text()).toBe(302);
      await createProject(
        { key: "VAULT", name: "Vault", default_assignee: owner },
        { as: "agent", baseUrl: rig.origin }
      );
      await rig.sql(
        `insert into session_projects (session_id, project_key) values ('${session}', 'VAULT')`,
        `insert into session_projects_filled default values on conflict do nothing`,
        `with file as (
        insert into artifacts (id, session_id, slug, name, kind, created_by, last_seq)
        values ('${artifactId}', '${session}', 'crane-notes', '${name}', 'image',
          jsonb_build_object('kind', 'session', 'id', '${session}'), 1)
        returning id, created_by
      ), opened as (
        insert into asks (id, artifact_id, author, question, asked_of)
        select '${askId}', id, created_by, '${question}', 'alice' from file
        returning id, artifact_id, author, question, asked_of, state, created_at
      )
      insert into events (artifact_id, seq, type, actor, payload, notify, created_at)
      select artifact_id, 1, 'ask.opened', author, to_jsonb(opened), false, created_at from opened`
      );
      const { plaintext: buffered } = await pushFor(rig, askId);
      const notice = { tag: `ask-${askId}`, title: `Agent: ${name}`, body: question };
      expect(buffered.notification.data).toMatchObject({ title: `Agent: ${name}`, body: question });
      expect(new URL(buffered.notification.data.navigate, rig.origin)).toMatchObject({
        pathname: "/",
        search: `?item=${askId}`,
      });
      await deliverRaw(worker, buffered);
      expect(await notifications(worker)).toMatchObject([notice]);
      await worker.evaluate(async (tag) => {
        const { registration } = self as unknown as { registration: ServiceWorkerRegistration };
        for (const shown of await registration.getNotifications({ tag })) shown.close();
      }, notice.tag);
      await expect.poll(() => tags(worker)).toEqual([]);

      const artifactUrl = `${rig.origin}/api/v1/artifacts/${artifactId}`;
      const readable = await context.request.get(artifactUrl);
      expect(readable.status()).toBe(200);
      expect(await readable.json()).toMatchObject({ id: artifactId, name });
      const listedAsk = expect.objectContaining({ id: askId });
      const publicInbox = await context.request.get(`${rig.origin}/api/v1/inbox`);
      expect(publicInbox.status()).toBe(200);
      expect(await publicInbox.json()).toEqual(expect.arrayContaining([listedAsk]));
      await rig.sql("update projects set visibility = 'private' where key = 'VAULT'");
      const denied = await context.request.get(artifactUrl);
      expect(denied.status()).toBe(404);
      expect(await denied.json()).toMatchObject({ code: "ARTIFACT_NOT_FOUND" });
      const privateInbox = await context.request.get(`${rig.origin}/api/v1/inbox`);
      expect(privateInbox.status()).toBe(200);
      expect(await privateInbox.json()).not.toEqual(expect.arrayContaining([listedAsk]));

      const recordAccess = (key: string[], refused: boolean) =>
        worker.evaluate(
          async ({ key, refused, login }) => {
            const storage = Reflect.get(self, "dispatchPushLabel");
            await storage.recordReadAccess(login, {
              keys: [key],
              refused,
              at: performance.timeOrigin + performance.now(),
            });
          },
          { key, refused, login: alice }
        );
      await recordAccess(["artifact", artifactId], true);
      await worker.evaluate(() => {
        const { registration } = self as unknown as { registration: ServiceWorkerRegistration };
        const show = registration.showNotification.bind(registration);
        const headings: string[] = [];
        Reflect.set(self, "agentDocumentPushHeadings", headings);
        registration.showNotification = async (heading, options) => {
          headings.push(heading);
          await show(heading, options);
        };
      });
      await deliverRaw(worker, buffered);
      expect(await worker.evaluate(() => Reflect.get(self, "agentDocumentPushHeadings"))).toEqual(
        []
      );
      expect(await notifications(worker)).toEqual([]);
      expect(buffered.notification.data).toMatchObject({ artifact_id: artifactId });

      const legacy = legacyProposal(buffered.notification);
      const approvalNotice = {
        ...legacy,
        tag: "ask-combined-approval",
        title: "Combined approval",
        body: `Approve the runbook and ${name}?`,
        data: {
          ...legacy.data,
          ask_id: "combined-approval",
          artifact_id: undefined,
          approval_artifact_ids: ["70000000-0000-4000-8000-000000000003", artifactId],
          complete: false,
        },
      };
      await deliverRaw(worker, { ...buffered, notification: approvalNotice });
      expect(
        await worker.evaluate(() => Reflect.get(self, "agentDocumentPushHeadings")),
        "a notice quoting the refused secondary document must stay closed"
      ).toEqual([]);

      await worker.evaluate(async ({ title, body, tag, data }) => {
        const { registration } = self as unknown as { registration: ServiceWorkerRegistration };
        const as_of = new Date(Date.parse(data.as_of) + 1_000).toISOString();
        await registration.showNotification(title, { body, tag, data: { ...data, as_of } });
      }, legacy);
      expect(await notifications(worker)).toMatchObject([notice]);
      Reflect.deleteProperty(legacy.data, "artifact_id");
      expect(await deliverProposed(worker, legacy)).toEqual([{ body: undefined, silent: true }]);
      await expect
        .poll(() => notifications(worker))
        .toMatchObject([{ title: "Dispatch", body: "" }]);

      await rig.sql("update projects set visibility = 'public' where key = 'VAULT'");
      const bySlug = await context.request.get(
        `${rig.origin}/api/v1/agents/${session}/artifacts/crane-notes`
      );
      expect(bySlug.status()).toBe(200);
      expect(await bySlug.json()).toMatchObject({ id: artifactId, name });
      await recordAccess(["agent-artifacts", session, "crane-notes"], false);
      await deliverRaw(worker, buffered);
      expect(await tags(worker)).not.toContain(notice.tag);

      const restored = await context.request.get(artifactUrl);
      expect(restored.status()).toBe(200);
      expect(await restored.json()).toMatchObject({ id: artifactId, name });
      await recordAccess(["artifact", artifactId], false);
      await deliverRaw(worker, buffered);
      expect(await notifications(worker)).toEqual(
        expect.arrayContaining([expect.objectContaining(notice)])
      );
    } finally {
      await context.close();
    }
  }
);

pushTest(
  "an older push for the same ask cannot make a later wait disappear",
  async ({ browser, rig }) => {
    const context = await signInAt(browser, rig.origin);
    try {
      await context.grantPermissions(["notifications"], { origin: rig.origin });
      await stubSubscribe(context, await newSubscription(rig.push));
      const page = await context.newPage();
      await page.goto(`${rig.origin}${settings}`);
      await optInOnDevice(page);
      const worker = await registered(page);
      await leaveAppForSyntheticPushes(page, rig.origin);
      const start = Date.now();
      const push = (id: string, waiting: string[], offset: number, body: string) => ({
        web_push: 8030,
        mutable: true,
        notification: {
          title,
          body,
          tag: `ask-${id}`,
          navigate: rig.origin,
          data: {
            ask_id: id,
            recipient_login: alice,
            waiting,
            complete: true,
            as_of: new Date(start + offset).toISOString(),
          },
        },
      });
      const older = push("first", ["first"], 0, "First wait");
      const middle = push(
        "second",
        ["second"],
        1_000,
        "Second ask starts after the first wait ends"
      );
      const latest = push("first", ["first", "second"], 2_000, "First ask waits again");

      await deliverRacing(page, worker, latest, older);
      await deliverShown(page, worker, middle);
      await expect.poll(() => tags(worker)).toEqual(["ask-first", "ask-second"]);
      expect((await notifications(worker)).find((row) => row.tag === "ask-first")).toMatchObject({
        body: latest.notification.body,
        data: { as_of: latest.notification.data.as_of },
      });
    } finally {
      await context.close();
    }
  }
);

interface PushRaceGate {
  readonly firstShow: Promise<void>;
  readonly readsAtSecondEvent: Promise<number>;
  release(): void;
}

async function deliverRacing(page: Page, worker: Worker, first: unknown, second: unknown) {
  const key = "dispatchPushRace";
  await worker.evaluate((key) => {
    const { registration } = self as unknown as { registration: ServiceWorkerRegistration };
    const get = registration.getNotifications;
    const show = registration.showNotification;
    const firstShow = Promise.withResolvers<void>();
    const readsAtSecondEvent = Promise.withResolvers<number>();
    const unblock = Promise.withResolvers<void>();
    let reads = 0;
    let events = 0;
    registration.getNotifications = (options) => {
      reads++;
      return get.call(registration, options);
    };
    registration.showNotification = async (title, options) => {
      firstShow.resolve();
      await unblock.promise;
      return show.call(registration, title, options);
    };
    const observe = () => {
      if (++events === 2) readsAtSecondEvent.resolve(reads);
    };
    self.addEventListener("push", observe);
    const gate: PushRaceGate = {
      firstShow: firstShow.promise,
      readsAtSecondEvent: readsAtSecondEvent.promise,
      release() {
        self.removeEventListener("push", observe);
        registration.getNotifications = get;
        registration.showNotification = show;
        unblock.resolve();
      },
    };
    Reflect.set(self, key, gate);
  }, key);
  try {
    await deliver(page, first);
    await worker.evaluate((key) => (Reflect.get(self, key) as PushRaceGate).firstShow, key);
    await deliver(page, second);
    expect(
      await worker.evaluate(
        (key) => (Reflect.get(self, key) as PushRaceGate).readsAtSecondEvent,
        key
      )
    ).toBe(1);
  } finally {
    await worker.evaluate((key) => {
      (Reflect.get(self, key) as PushRaceGate).release();
      Reflect.deleteProperty(self, key);
    }, key);
  }
}

async function leaveAppForSyntheticPushes(page: Page, origin: string): Promise<void> {
  await page.goto(`${origin}/push-label.js`);
  await expect
    .poll(() => page.evaluate(() => navigator.serviceWorker.controller?.scriptURL))
    .toBe(`${origin}/sw.js`);
}

pushTest("a proposed notification uses the same keep and close rules", async ({ browser, rig }) => {
  const context = await signInAt(browser, rig.origin);
  try {
    await context.grantPermissions(["notifications"], { origin: rig.origin });
    await stubSubscribe(context, await newSubscription(rig.push));
    const page = await context.newPage();
    await page.goto(`${rig.origin}${settings}`);
    await optInOnDevice(page);
    const worker = await registered(page);
    await leaveAppForSyntheticPushes(page, rig.origin);
    const start = Date.now();
    const push = (id: string, waiting: string[], offset: number, body: string) => ({
      title,
      body,
      navigate: rig.origin,
      tag: `ask-${id}`,
      data: {
        ask_id: id,
        recipient_login: alice,
        waiting,
        complete: true,
        as_of: new Date(start + offset).toISOString(),
      },
    });
    const old = push("first", ["first"], 0, "Earlier wait");
    const finished = push("finished", ["finished"], 1_000, "Later to be answered");
    const latest = push("first", ["first"], 2_000, "Current wait");

    expect(await deliverProposed(worker, finished)).toMatchObject([
      { body: finished.body, silent: false },
    ]);
    expect(await deliverProposed(worker, latest)).toMatchObject([
      { body: latest.body, silent: false },
    ]);
    await expect.poll(() => tags(worker)).toEqual([latest.tag]);
    expect(await deliverProposed(worker, old)).toEqual([{ body: latest.body, silent: true }]);
    await expect
      .poll(() => notifications(worker))
      .toMatchObject([
        { tag: latest.tag, body: latest.body, data: { ...latest.data, navigate: rig.origin } },
      ]);
  } finally {
    await context.close();
  }
});

pushTest("a new wait alerts again while a retry does not", async ({ browser, rig }) => {
  const context = await signInAt(browser, rig.origin);
  try {
    await context.grantPermissions(["notifications"], { origin: rig.origin });
    await stubSubscribe(context, await newSubscription(rig.push));
    const page = await context.newPage();
    await page.goto(`${rig.origin}${settings}`);
    await optInOnDevice(page);
    const worker = await registered(page);
    await leaveAppForSyntheticPushes(page, rig.origin);
    const found = new Date().toISOString();
    const later = new Date(Date.parse(found) + 1_000).toISOString();
    const data = {
      ask_id: "repeat",
      recipient_login: alice,
      waiting: ["repeat"],
      complete: true,
      as_of: found,
      found_at: found,
    };
    const notice = { title, body: question, navigate: rig.origin, tag: "ask-repeat", data };
    await deliverProposed(worker, notice);
    const next = { ...notice, data: { ...data, as_of: later, found_at: later } };
    expect(await deliverProposed(worker, next)).toMatchObject([{ renotify: true }]);
    expect(await deliverProposed(worker, next)).toMatchObject([{ renotify: false }]);
  } finally {
    await context.close();
  }
});

interface ProposedNotice {
  readonly title: string;
  readonly body: string;
  readonly navigate: string;
  readonly tag: string;
  readonly data: object;
}

async function deliverProposed(worker: Worker, notification: ProposedNotice) {
  const { shown, rejection } = await proposedPresentation(worker, notification);
  if (rejection !== undefined) throw new Error(rejection);
  return shown;
}

function proposedPresentation(
  worker: Worker,
  notification: ProposedNotice,
  { failNotificationRead = false } = {}
) {
  const input = { notification, failNotificationRead };
  return worker.evaluate(async ({ notification, failNotificationRead }) => {
    const { title, body, navigate, tag, data } = notification;
    const { registration, PushEvent } = self as unknown as {
      registration: ServiceWorkerRegistration;
      PushEvent: new (
        type: string,
        init: { data: null; notification: Notification }
      ) => Event & {
        readonly data: unknown;
      };
    };
    const show = registration.showNotification.bind(registration);
    const stagingTag = "fixture-proposed";
    await show(title, { body, data, tag: stagingTag, silent: false });
    const [proposal] = await registration.getNotifications({ tag: stagingTag });
    if (!proposal) throw new Error("The fixture did not create the proposed notification");
    proposal.close();
    Object.defineProperties(proposal, { tag: { value: tag }, navigate: { value: navigate } });
    const event = new PushEvent("push", { data: null, notification: proposal });
    if (Reflect.get(event, "notification") !== proposal) {
      Object.defineProperty(event, "notification", { value: proposal });
    }
    if (event.data !== null) Object.defineProperty(event, "data", { value: null });

    const waits: Promise<unknown>[] = [];
    Object.defineProperty(event, "waitUntil", {
      value: (work: Promise<unknown>) => waits.push(work),
    });
    const shown: { body?: string; silent?: boolean | null; renotify?: boolean }[] = [];
    const original = registration.showNotification;
    registration.showNotification = (heading, options) => {
      const renotify = options && Reflect.get(options, "renotify");
      shown.push({
        body: options?.body,
        silent: options?.silent,
        ...(typeof renotify === "boolean" ? { renotify } : {}),
      });
      return show(heading, options);
    };
    const get = registration.getNotifications;
    let readFailedAfterShows: number | undefined;
    if (failNotificationRead) {
      registration.getNotifications = () => {
        registration.getNotifications = get;
        readFailedAfterShows = shown.length;
        return Promise.reject(new Error("The worker could not read notifications"));
      };
    }
    try {
      self.dispatchEvent(event);
      if (waits.length !== 1) throw new Error("The worker did not handle the proposed push");
      const [handling] = await Promise.allSettled(waits);
      return {
        shown,
        readFailedAfterShows,
        rejection: handling?.status === "rejected" ? String(handling.reason) : undefined,
      };
    } finally {
      registration.showNotification = original;
      registration.getNotifications = get;
    }
  }, input);
}
