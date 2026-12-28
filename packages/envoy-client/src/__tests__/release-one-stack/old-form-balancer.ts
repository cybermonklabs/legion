import { randomUUID } from "node:crypto";
import { connect, createServer, type Socket } from "node:net";
import { until } from "@legion/test-fixtures/wait";
import {
  bringsAsOwnTurn,
  newInputText,
  startOmpSession,
  startRecordingProxy,
  stringsIn,
} from "../../../test/release-one-stack";
import { LEGION_TEST_OMP, running, type StackHarness } from "./stack-harness";

const isWrite = (route: string): boolean =>
  /\/(messages|comments)\/[^/]+\/(deliveries|reply|direct-replies)/.test(route);

/** Hands each connection to the server `next` names when it opens, and keeps it there. A 503 that
 *  says `Connection: close` ends its connection, as Go's server ends it. */
async function startBalancer(next: () => string) {
  const open = new Set<Socket>();
  let connections = 0;
  const server = createServer((client) => {
    connections += 1;
    open.add(client);
    const upstream = connect(Number(new URL(next()).port), "127.0.0.1");
    client.on("data", (bytes) => upstream.write(bytes));
    upstream.on("data", (bytes) => {
      client.write(bytes);
      const head = bytes.toString("latin1").split("\r\n\r\n")[0] ?? "";
      if (/^HTTP\/1\.1 503/.test(head) && /\r\nconnection: close/i.test(head)) client.end();
    });
    const end = (): void => {
      open.delete(client);
      client.destroy();
      upstream.destroy();
    };
    for (const side of [client, upstream]) side.on("close", end).on("error", end);
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const address = server.address();
  if (address === null || typeof address === "string") throw new Error("the balancer has no port");
  return {
    url: `http://127.0.0.1:${address.port}`,
    connections: () => connections,
    dropAll: () => {
      for (const client of open) client.destroy();
    },
    stop: async () => {
      for (const client of open) client.destroy();
      server.close();
    },
  };
}

export async function reportsTheBalancer(harness: StackHarness, label: string): Promise<void> {
  const { cleanup, directPost, phase, repliesTo, stand, turnsOf } = harness;
  const dispatch = running(harness.stack, "the Dispatch stack");
  const older = await phase("the older build beside release 1", () =>
    dispatch.startProcess({ binary: harness.baseBinary() })
  );
  let target: "older" | "release 1" = "release 1";
  let closes = false;
  let losesNext = false;
  const log: string[] = [];
  const olderProxy = startRecordingProxy(() => older.url, {
    after: ({ method, path: route }, headers, answer) => {
      if (method === "GET" || !isWrite(route)) return answer;
      if (answer.status !== 404) {
        log.push(`older ${answer.status}`);
        return answer;
      }
      log.push("older 503");
      target = "release 1";
      const key = headers.get("idempotency-key");
      return Response.json(
        { error: "this process cannot read the post yet", code: "RECOVERY_UNREADABLE" },
        {
          status: 503,
          headers: {
            ...(key === null ? {} : { "Idempotency-Key": key }),
            ...(closes ? { Connection: "close" } : {}),
          },
        }
      );
    },
  });
  const releaseProxy = startRecordingProxy(() => dispatch.url, {
    after: ({ method, path: route }, _headers, answer) => {
      if (method === "GET" || !isWrite(route)) return answer;
      if (losesNext) {
        losesNext = false;
        log.push(`release 1 ${answer.status}, lost`);
        target = "older";
        balancer.dropAll();
        return answer;
      }
      log.push(`release 1 ${answer.status}`);
      return answer;
    },
  });
  const balancer = await startBalancer(() => (target === "older" ? olderProxy.url : releaseProxy.url));
  cleanup.push(
    () => balancer.stop(),
    () => olderProxy.stop(),
    () => releaseProxy.stop()
  );
  const session = await phase(`session ${label}`, () =>
    startOmpSession(
      running(LEGION_TEST_OMP, "LEGION_TEST_OMP"),
      label,
      harness.sessionStackAt(balancer.url, dispatch.token),
      cleanup
    )
  );
  const begin = (at: "older" | "release 1"): number => {
    log.length = 0;
    target = at;
    balancer.dropAll();
    return balancer.connections();
  };
  const report = (what: string, facts: object): void => {
    process.stderr.write(
      `TRIAL ${label} ${closes ? "close" : "open "} ${what} ${JSON.stringify({ writes: [...log], ...facts })}\n`
    );
  };

  for (const closing of [true, false]) {
    closes = closing;
    for (const loses of [false, true]) {
      const question = `Which flag gates it ${randomUUID()}`;
      const text = `The canary flag ${randomUUID()}.`;
      const asked = Promise.withResolvers<number>();
      stand().answer((turn) => {
        if (turn.label !== label || !newInputText(turn).includes(question)) return undefined;
        const connections = begin(loses ? "release 1" : "older");
        losesNext = loses;
        asked.resolve(connections);
        return [{ type: "text", text }];
      });
      const { id } = await directPost(session.sid, { body: question, delivery: "btw" });
      const before = await asked.promise;
      const began = performance.now();
      await until(
        `${label}'s answer to settle`,
        () => /^release 1 \d+$/.test(log.at(-1) ?? "") || performance.now() - began > 36_000
      );
      await Bun.sleep(1_500);
      const replies = await repliesTo(id);
      report(loses ? "repeat after a lost answer" : "answer", {
        stored: replies.map((reply) => reply.body === text),
        connections: balancer.connections() - before,
        ms: Math.round(performance.now() - began),
      });
      await session.settled();
    }
    const mark = turnsOf(label, 0).length;
    const before = begin("older");
    const body = `Take this ${randomUUID()}`;
    const { id } = await directPost(session.sid, { body, delivery: "steer" });
    const turn = await until(`${label}'s turn on the post`, () =>
      turnsOf(label, 0)
        .slice(mark)
        .find((each) => stringsIn(each.request.body.messages).some((words) => words.includes(body)))
    );
    await session.settled();
    report("take", {
      ownWords: bringsAsOwnTurn(turn, id, body),
      turns: turnsOf(label, 0)
        .slice(mark)
        .filter((each) => newInputText(each).includes(body)).length,
      connections: balancer.connections() - before,
    });
  }
}
