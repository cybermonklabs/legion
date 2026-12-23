/** @stack real The Dispatch standby takes over an unsent push after a process crash. */
import { expect } from "@playwright/test";
import { createAsk, createIssue, createProject } from "./api";
import { alice, newSubscription, pushFor, received, signInAt } from "./push-browser-fixture";
import { pushTest } from "./push-rig";

// Chromium's headless shell cannot show persistent notifications, even with permission granted.
pushTest.use({ channel: "chromium" });

pushTest.skip(Boolean(process.env.PLAYWRIGHT_BASE_URL), "this row starts its own keyed servers");

// SLOW(>=2s): Boots a second real process and waits for the crashed sender's lease to expire.
pushTest(
  "the standby sends an already-due push after the sender crashes",
  async ({ browser, rig }) => {
    const holder =
      "select holder from duty_holds where name = 'push-sender' and expires_at > now()";
    await expect.poll(() => rig.sql(holder)).not.toBe("");
    const primaryHolder = await rig.sql(holder);
    const standby = await rig.startStandby();
    expect(standby.primaryPID).not.toBe(standby.standbyPID);
    expect(await rig.sql(holder)).toBe(primaryHolder);
    const context = await signInAt(browser, rig.origin);
    try {
      for (const origin of [rig.origin, standby.origin]) {
        const who = await context.request.get(`${origin}/auth/whoami`);
        expect(who.ok()).toBe(true);
        expect(await who.json()).toMatchObject({ login: alice });
      }
      const subscription = await newSubscription(rig.push);
      const registered = await context.request.post(`${rig.origin}/api/v2/me/push-subscriptions`, {
        data: { ...subscription, device_label: "Failover test device" },
        headers: { Origin: rig.origin },
      });
      expect(registered.ok()).toBe(true);
      const agent = { as: "agent", baseUrl: rig.origin } as const;
      await createProject({ key: "PAIR", name: "Push failover", default_assignee: alice }, agent);
      const issue = await createIssue({ project: "PAIR", title: "Release plan" }, agent);
      const first = await createAsk(
        issue.key,
        { question: "One push while both processes run?" },
        agent
      );
      await pushFor(rig, first.id);
      expect(
        (await received(rig.push)).map((row) => row.plaintext.notification.data.ask_id)
      ).toEqual([first.id]);

      // KEY SHARE permits insertion of the due row, while the send waits for NO KEY UPDATE.
      const block = rig.openDatabaseSession();
      let secondID: string;
      try {
        await block.query(
          "begin",
          "select 1 from push_subscriptions where login = 'alice' for no key update"
        );
        const second = await createAsk(
          issue.key,
          { question: "Is this still due after A stops?" },
          agent
        );
        secondID = second.id;
        await expect
          .poll(() =>
            rig.sql(
              `select count(*) from push_deliveries where ask_id = '${secondID}' and sent_at is null`
            )
          )
          .toBe("1");
        expect(
          (await received(rig.push)).map((row) => row.plaintext.notification.data.ask_id)
        ).toEqual([first.id]);
        expect(await rig.sql(holder)).toBe(primaryHolder);
        await standby.crashPrimary();
        expect(await rig.sql("select holder from duty_holds where name = 'push-sender'")).toBe(
          primaryHolder
        );
      } finally {
        block.close();
      }
      await expect
        .poll(
          async () => {
            const current = await rig.sql(holder);
            return current !== "" && current !== primaryHolder;
          },
          { timeout: 15_000 }
        )
        .toBe(true);
      await pushFor(rig, secondID);
      await expect
        .poll(() =>
          rig.sql(
            `select count(*) from push_deliveries where ask_id = '${secondID}' and sent_at is not null`
          )
        )
        .toBe("1");
      expect(
        (await received(rig.push)).map((row) => row.plaintext.notification.data.ask_id)
      ).toEqual([first.id, secondID]);
    } finally {
      await context.close();
    }
  }
);
