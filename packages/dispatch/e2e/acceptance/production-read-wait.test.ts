import { expect, test } from "bun:test";
import { fixture, sentSessions, slug } from "./production-read-shell.fixture";

const protocol: [name: string, drive: () => Promise<void>][] = [];

protocol.push([
  "require a full wait on the current attempt; ignore a consumed receipt",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const first = await f.run("wait", [slug], {
        FIXTURE_POLL_COST: "21000",
        FIXTURE_RECEIPTS: '{"1":{"psqlStatus":2,"retry":"statement_timeout","availableAt":780000}}',
      });
      const calls = f.calls();
      const uploads = calls.filter(({ command }) => command === "artifact");
      expect(uploads.map(({ at }) => at)).toEqual([0, 801_000]);
      expect(calls.some(({ command, at }) => command === "doc-read" && at === 801_000)).toBe(true);
      const premature = await f.run("request", ["--resend"]);
      expect(premature).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("no unanswered wait"),
      });
      expect(first).toMatchObject({
        status: 3,
        elapsed: 900_000,
        stderr: expect.stringContaining("run production-read-wait.sh again"),
      });
      expect(sentSessions(f.calls())).toHaveLength(2);

      const renewed = await f.run("wait", [slug], { FIXTURE_POLL_COST: "20000" });
      expect(renewed).toMatchObject({
        status: 3,
        elapsed: 900_000,
        stderr: "UNKNOWN: the controller did not answer",
      });
      expect(await f.run("request", ["--resend"])).toMatchObject({ status: 0, stdout: slug });
      const after = f.calls();
      expect(after.filter(({ command }) => command === "artifact")).toHaveLength(2);
      const sends = after.filter(({ command }) => command === "send-to-agent");
      expect(sends).toHaveLength(3);
      expect(sends[2].args).toEqual(sends[1].args);
    } finally {
      f.close();
    }
  },
]);

const lateReply = '{"1":{"psqlStatus":0,"retry":null,"availableAt":895000}}';
const receipts = { FIXTURE_RECEIPTS: '{"1":{"psqlStatus":0,"retry":null}}' };
const emptyPolls = { FIXTURE_POLL_COST: "20000" };

for (const arrival of [
  "receipt between last poll and cap",
  "retryable receipt between last poll and cap",
  "receipt after the one resend",
] as const) {
  protocol.push([
    `collect a ${arrival}`,
    async () => {
      const f = fixture();
      try {
        const lostAck = { FIXTURE_UNCONFIRMED_SEND: "1" };
        const offeredBeforeCap = arrival !== "receipt after the one resend";
        const retryable = arrival === "retryable receipt between last poll and cap";
        const offered = retryable
          ? '{"1":{"psqlStatus":3,"retry":"statement_timeout","availableAt":895000}}'
          : lateReply;
        const started = await f.run("request", [], offeredBeforeCap ? {} : lostAck);
        expect(started.status).toBe(offeredBeforeCap ? 0 : 3);
        const timedOut = await f.run("wait", [slug], {
          ...emptyPolls,
          ...(offeredBeforeCap ? { FIXTURE_RECEIPTS: offered } : {}),
        });
        expect(timedOut).toMatchObject({ elapsed: 900_000, status: 3 });
        const polls = f.calls().filter(({ command }) => command === "doc-read");
        expect(polls.at(-1)?.at).toBe(875_000);
        if (offeredBeforeCap) {
          const gathered = await f.run("request", ["--resend"], {
            FIXTURE_CLOCK_START_AT: "900000",
            FIXTURE_RECEIPTS: offered,
          });
          if (retryable) {
            expect(gathered).toMatchObject({
              status: 3,
              stderr: expect.stringContaining("answered with a retryable error"),
            });
          } else {
            expect(gathered).toMatchObject({ status: 0, stdout: slug });
          }
          expect(sentSessions(f.calls())).toHaveLength(1);
          const after = await f.run("wait", [slug], {
            FIXTURE_CLOCK_START_AT: "900000",
            FIXTURE_RECEIPTS: retryable
              ? '{"1":{"psqlStatus":3,"retry":"statement_timeout","availableAt":895000},"2":{"psqlStatus":0,"retry":null}}'
              : offered,
          });
          expect(after.status, after.stderr).toBe(0);
        } else {
          const resend = await f.run("request", ["--resend"], lostAck);
          expect(resend.status).toBe(3);
          const missingAfterResend = await f.run("wait", [slug], emptyPolls);
          expect(missingAfterResend).toMatchObject({ elapsed: 900_000, status: 3 });
          const gathered = await f.run("wait", [slug], receipts);
          expect(gathered.status, gathered.stderr).toBe(0);
          expect(sentSessions(f.calls())).toHaveLength(2);
          expect((await f.run("request", ["--resend"], receipts)).status).toBe(3);
        }
        const saved = JSON.parse(f.file(`${slug}.receipt.json`));
        expect(saved.attempt).toBe(retryable ? 2 : 1);
        expect(f.file(`${slug}.stdout`)).toBe("fixture stdout bytes\n");
        expect(f.calls().filter(({ command }) => command === "artifact")).toHaveLength(
          retryable ? 2 : 1
        );
      } finally {
        f.close();
      }
    },
  ]);
}

protocol.push([
  "collect a receipt that arrives during controller resolution",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const unanswered = await f.run("wait", [requested.stdout], emptyPolls);
      expect(unanswered).toMatchObject({
        status: 3,
        elapsed: 900_000,
        stderr: "UNKNOWN: the controller did not answer",
      });
      const callsBefore = f.calls().length;
      const rolesBefore = f.roles.length;
      f.setRoleLookupCost(5_000);
      const collected = await f.run("request", ["--resend"], {
        FIXTURE_CLOCK_START_AT: "900000",
        FIXTURE_RECEIPTS: '{"1":{"psqlStatus":0,"retry":null,"availableAt":903000}}',
      });
      expect(collected).toMatchObject({ status: 0, stdout: requested.stdout });
      expect(f.roles).toHaveLength(rolesBefore + 1);
      expect(
        f
          .calls()
          .slice(callsBefore)
          .map(({ command, at }) => ({ command, at }))
      ).toEqual([
        { command: "doc-read", at: 900_000 },
        { command: "doc-read", at: 905_000 },
      ]);
      expect(sentSessions(f.calls())).toHaveLength(1);
      expect(f.file(`${requested.stdout}.stdout`)).toBe("fixture stdout bytes\n");
    } finally {
      f.close();
    }
  },
]);

test.each(protocol)("reader protocol: %s", async (_name, drive) => drive(), 45_000);
