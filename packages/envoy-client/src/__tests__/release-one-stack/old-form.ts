import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { toolResultsIn } from "../../../../pi-shared/test/omp-harness";
import {
  bringsAsOwnTurn,
  newInputText,
  startOmpSession,
  startRecordingProxy,
  stringsIn,
} from "../../../test/release-one-stack";
import { LEGION_TEST_OMP, running, type StackHarness } from "./stack-harness";

type Way = "older" | "busy" | "never";

export async function reportsTheOldForm(harness: StackHarness, label: string): Promise<void> {
  const { cleanup, directPost, phase, repliesTo, stand, turnsOf } = harness;
  const dispatch = running(harness.stack, "the Dispatch stack");
  const older = await phase("the older build beside release 1", () =>
    dispatch.startProcess({ binary: harness.baseBinary() })
  );
  let way: Way | undefined;
  let busyLeft = 0;
  const isWrite = (route: string): boolean => /\/(messages|comments)\/[^/]+\/(deliveries|reply|direct-replies)/.test(route);
  const answers: string[] = [];
  const proxy = startRecordingProxy(
    ({ method, path: route }) => (way === "older" && method !== "GET" && isWrite(route) ? older.url : dispatch.url),
    {
      answer: ({ method, path: route }, headers) => {
        if ((way !== "busy" && way !== "never") || method === "GET" || !isWrite(route) || busyLeft === 0) return undefined;
        busyLeft -= 1;
        const key = headers.get("idempotency-key");
        return Response.json(
          { error: "this process cannot read the post yet", code: "RECOVERY_UNREADABLE" },
          { status: 503, headers: key === null ? {} : { "Idempotency-Key": key } }
        );
      },
    }
  );
  cleanup.push(() => proxy.stop());
  const session = await phase(`session ${label}`, () =>
    startOmpSession(
      running(LEGION_TEST_OMP, "LEGION_TEST_OMP"),
      label,
      harness.sessionStackAt(proxy.url, dispatch.token),
      cleanup
    )
  );
  const writesOf = (id: string): string[] =>
    proxy.requests
      .filter((request) => request.method !== "GET" && request.path.includes(id))
      .map((request) => `${request.status} ${request.method} ${request.path.replace(id, "ID")}`);
  const heard = (mark: number, without: string): string =>
    turnsOf(label, 0)
      .slice(mark)
      .map(newInputText)
      .join("\n")
      .replaceAll(without, "")
      .replace(/\s+/g, " ")
      .trim()
      .slice(0, 900);
  const report = (what: string, facts: object): void => {
    answers.push(what);
    process.stderr.write(`TRIAL ${label} ${what} ${JSON.stringify(facts)}\n`);
  };

  for (const by of [undefined, "older", "busy", "never"] as const) {
    const mark = turnsOf(label, 0).length;
    way = by;
    busyLeft = by === "never" ? Number.POSITIVE_INFINITY : 2;
    const body = `Take this ${randomUUID()}`;
    const { id } = await directPost(session.sid, { body, delivery: "steer" });
    const turn = await until(`${label}'s turn on the post`, () =>
      turnsOf(label, 0).slice(mark).find((each) => stringsIn(each.request.body.messages).some((text) => text.includes(body)))
    );
    await session.settled();
    report(`take by ${by ?? "release 1"}`, { writes: writesOf(id), ownWords: bringsAsOwnTurn(turn, id, body) });
    way = undefined;
  }
  for (const by of [undefined, "older", "busy", "never"] as const) {
    const question = `Which flag gates it ${randomUUID()}`;
    const text = `The canary flag ${randomUUID()}.`;
    const mark = turnsOf(label, 0).length;
    const asked = Promise.withResolvers<void>();
    stand().answer((turn) => {
      if (turn.label !== label || !newInputText(turn).includes(question)) return undefined;
      way = by;
      busyLeft = by === "never" ? Number.POSITIVE_INFINITY : 2;
      asked.resolve();
      return [{ type: "text", text }];
    });
    const { id } = await directPost(session.sid, { body: question, delivery: "btw" });
    await asked.promise;
    await until(`${label}'s answer to be sent`, () => writesOf(id).length > (by === "busy" ? 2 : 0));
    await Bun.sleep(by === "never" ? 36_000 : 6_000);
    const stored = (await repliesTo(id)).map((reply) => reply.body === text);
    way = undefined;
    const read = `Read what came in ${randomUUID()}.`;
    await session.settled();
    session.send({ type: "prompt", message: read });
    await until(`${label}'s turn on what came in`, () =>
      turnsOf(label, 0).some((turn) => newInputText(turn).includes(read) && toolResultsIn(turn.request).length === 0)
    );
    report(`answer by ${by ?? "release 1"}`, { writes: writesOf(id), stored, later: (await repliesTo(id)).length, heard: heard(mark, read) });
  }
}
