import { expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { ListenInbox } from "../listen-inbox";
import { type ListenNextOptions, listenNext } from "../listen-next";
import { takePlace } from "../listen-place";
import { ListenRecord } from "../listen-record";

const root = temporaryDirectory("listen-next-");
const START = Date.parse("2027-01-02T10:20:30.400Z");

async function taken(directory: string, name: "listen" | "listen-next"): Promise<() => void> {
  const place = await takePlace(directory, name);
  if ("pid" in place) throw new Error(`process ${place.pid} has the place`);
  return place.leave;
}

class Reader {
  readonly directory = mkdtempSync(join(root, "session-"));
  readonly inbox = new ListenInbox(this.directory);
  written = "";
  said: string[] = [];
  waited = 0;

  next(options: Partial<ListenNextOptions> = {}): Promise<number> {
    this.written = "";
    this.said = [];
    return listenNext({
      directory: this.directory,
      write: async (text) => {
        this.written += text;
      },
      say: (text) => this.said.push(text),
      now: () => START + this.waited,
      sleep: async (ms) => {
        this.waited += ms;
      },
      ...options,
    });
  }
}

test("--next gives out what is unread in its order, says what time it is, and deletes it", async () => {
  const r = new Reader();
  for (const word of ["one", "two", "three"]) r.inbox.put(word, `text ${word}`);
  expect(await r.next()).toBe(0);
  expect(r.written).toBe(
    "It is 2027-01-02T10:20:30Z now.\n\ntext one\n\ntext two\n\ntext three\n\n"
  );
  expect(r.inbox.unread()).toEqual([]);
  expect([r.said, r.waited]).toEqual([[], 0]);
});

test("a text that is put twice before it is read is given out once", async () => {
  const r = new Reader();
  r.inbox.put("one", "text one");
  r.inbox.put("two", "text two");
  r.inbox.put("one", "text one");
  await r.next();
  expect(r.written.match(/text \w+/g)).toEqual(["text one", "text two"]);
});

test("--next waits while a listener runs, and gives out the message that comes", async () => {
  const r = new Reader();
  const leave = await taken(r.directory, "listen");
  const hour = 60 * 60 * 1_000;
  const code = await r.next({
    sleep: async () => {
      r.waited += hour / 4;
      if (r.waited === hour) r.inbox.put("one", "text one");
    },
  });
  leave();
  expect([code, r.waited]).toEqual([0, hour]);
  expect(r.written).toContain("text one");
});

test("--next without a listener ends with a status of its own, and says how to start one", async () => {
  const r = new Reader();
  expect(await r.next()).toBe(3);
  expect(r.waited).toBe(10_000);
  expect(r.written).toBe("");
  expect(r.said.join("")).toContain(
    "in the background: dispatch listen --server <wss://host/path>"
  );

  const record = new ListenRecord(r.directory, START);
  record.start(["notifications.dispatch.ACME-1.>"], "wss://envoy.example.com/v1/");
  record.stoppedFor("This agent token was revoked.");
  expect(await r.next()).toBe(3);
  expect(r.said.join("")).toContain("This agent token was revoked.");
  expect(r.said.join("")).toEndWith(
    "in the background: dispatch listen --server wss://envoy.example.com/v1/ --follow 'notifications.dispatch.ACME-1.>'"
  );
});

test("a listener that comes while --next waits is waited for", async () => {
  const r = new Reader();
  let leave = () => {};
  const code = await r.next({
    sleep: async (ms) => {
      r.waited += ms;
      if (r.waited === 9_000) leave = await taken(r.directory, "listen");
      if (r.waited === 60_000) r.inbox.put("one", "text one");
    },
  });
  leave();
  expect([code, r.waited]).toEqual([0, 60_000]);
});

test("a message that cannot be written out stays unread", async () => {
  const r = new Reader();
  r.inbox.put("one", "text one");
  r.inbox.put("two", "text two");
  const write = async (text: string) => {
    if (text.includes("two")) throw new Error("EPIPE");
  };
  expect(await r.next({ write })).toBe(1);
  expect(r.said.join("")).toContain("it stays unread: EPIPE");
  expect(await r.next()).toBe(0);
  expect(r.written.match(/text \w+/g)).toEqual(["text two"]);
});

test("long messages come in parts that an agent's tool does not cut", async () => {
  const r = new Reader();
  for (const word of ["a", "b", "c"]) r.inbox.put(word, word.repeat(15_000));
  expect(await r.next()).toBe(0);
  expect(r.written).toContain("aaa");
  expect(r.written).not.toContain("bbb");
  expect(r.written).toEndWith("More messages wait: 2. Run dispatch listen --next again.\n");
  expect(r.inbox.unread()).toHaveLength(2);
});

test("a second --next of the session is refused and takes nothing", async () => {
  const r = new Reader();
  r.inbox.put("one", "text one");
  const leave = await taken(r.directory, "listen-next");
  expect(await r.next()).toBe(2);
  leave();
  expect(r.said).toEqual([expect.stringContaining(`in process ${process.pid}`)]);
  expect(r.inbox.unread()).toHaveLength(1);
});
