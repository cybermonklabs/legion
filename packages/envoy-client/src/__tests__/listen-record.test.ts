import { expect, test } from "bun:test";
import { mkdtempSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { ListenRecord } from "../listen-record";
import type { SessionNews } from "../native/host";

const root = temporaryDirectory("listen-record-");
const SERVER = "wss://envoy.example.com/v1/";
const TOPIC = "notifications.dispatch.ACME-1.>";

const news = (part: Partial<SessionNews>): SessionNews => ({
  answered: [],
  refused: [],
  takenOff: [],
  takenOn: [],
  ...part,
});

const list = (topics: readonly string[], what: readonly string[] = []) => ({
  topics,
  leavesOut: what.length === 0 ? [] : topics.map((topic) => ({ topic, what })),
  at: { logId: "log", listSeq: 7n, write: "w", cameBy: 3n },
});

test("a loss of the record is known to each start until Envoy tells the session's projects", () => {
  const directory = mkdtempSync(join(root, "session-"));
  const start = () => new ListenRecord(directory, 1).start([], SERVER).projectRecord;
  expect(start()).toBe("none");
  writeFileSync(join(directory, "listen.json"), "{");
  expect([start(), start()]).toEqual(["lost", "lost"]);
  const record = new ListenRecord(directory, 1);
  expect(record.wasLost).toBe(false);
  expect(record.wholeList()).toBe("not-known");
  record.news(news({ projectRecord: "the projects" }));
  expect(start()).toBe("the projects");
});

test("a start gives the library the list that Envoy answered, with what its topics do not bring", () => {
  const directory = mkdtempSync(join(root, "session-"));
  const first = new ListenRecord(directory, 1);
  const { changes = [] } = first.start([TOPIC], SERVER);
  expect(changes).toEqual([expect.objectContaining({ kind: "follow", topic: TOPIC })]);
  const answered = changes.map(({ id }) => id);
  first.news(news({ answered, list: list([TOPIC], ["private_projects"]) }));
  first.news(news({ pathChangeSaved: "a change" }));

  const second = new ListenRecord(directory, 1);
  expect(second.leavesOut()).toEqual([{ topic: TOPIC, what: ["private_projects"] }]);
  expect(second.start([TOPIC], SERVER)).toMatchObject({
    changes: [],
    savedList: { topics: [TOPIC], at: { listSeq: 7n, cameBy: 3n } },
    pathChangeSaved: "a change",
  });
  second.news(news({ takenOff: [{ topic: TOPIC, reason: "no_right" }] }));
  expect([[...second.topics()], second.leavesOut()]).toEqual([[], []]);
});
