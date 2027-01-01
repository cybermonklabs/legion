import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import * as path from "node:path";
import { REVIEWER, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { openMail, type Store } from "../../test/native/readme-session-mail";
import type { SessionNews } from "../native/host";

const PACKAGE = path.resolve(import.meta.dir, "../..");
const text = (name: string) => readFileSync(path.join(PACKAGE, name), "utf-8");

test("the README's programs are the files that the type check compiles", () => {
  const section = text("README.md").split("\n## Session mail\n")[1]?.split("\n## ")[0] ?? "";
  expect([...section.matchAll(/```ts\n([\s\S]*?)```/g)].map(([, code]) => code)).toEqual([
    text("test/native/readme-session-mail.ts"),
    text("test/native/readme-clear.ts"),
  ]);
});

test("the README's host for a session that moves is the file that the round trip plays", () => {
  const [, code] =
    text("README.md").match(/between the two mail paths\n[\s\S]*?```ts\n([\s\S]*?)```/) ?? [];
  expect(code).toBe(text("test/native/readme-session-move.ts"));
});

test("the README's program shows a message once, also after a start before its receipt", async () => {
  const bench = new Bench();
  const handled = new Set<string>();
  const news: SessionNews[] = [];
  const shown: string[] = [];
  const store: Store = {
    start: () => {
      const list = news.filter((one) => one.list !== undefined).at(-1)?.list;
      return {
        changes: [],
        listConfirmedAt: bench.startedAt,
        isNew: list === undefined,
        ...(list === undefined ? {} : { savedList: list }),
      };
    },
    isHandled: (id) => handled.has(id),
    handled: async (id) => {
      handled.add(id);
    },
    save: async (one) => {
      news.push(one);
    },
    topics: async () => [],
  };
  const open = () => openMail(bench.opening(), store, async (what) => void shown.push(what));

  const before = open();
  await bench.run(100);
  await before.ready;
  bench.service.settings.isAway = true;
  bench.store(11);
  await bench.run(100);
  const closed = before.close(1_000);
  await bench.run(1_000);
  await closed;
  expect(bench.service.place(SESSION).seq).toBe(0n);

  bench.service.settings.isAway = false;
  open().want(REVIEWER);
  bench.store(12);
  await bench.run(60_000);
  bench.roles.store("for the role");
  await bench.run(1_000);
  expect(shown).toEqual(["m11", "m12", "for the role"]);
  expect(bench.service.place(SESSION).seq).toBe(2n);
});

test("the README's program has saved a gap before the service hears that it is handled", async () => {
  const bench = new Bench();
  const saved: string[] = [];
  const shown: string[] = [];
  const write = Promise.withResolvers<void>();
  const store: Store = {
    start: () => ({ changes: [], listConfirmedAt: bench.startedAt, isNew: true }),
    isHandled: (id) => saved.includes(id),
    handled: async (id) => {
      await write.promise;
      saved.push(id);
    },
    save: async () => {},
    topics: async () => [],
  };
  const mail = openMail(bench.opening(), store, async (what) => void shown.push(what));
  await bench.run(100);
  bench.service.storeGap(SESSION);
  await bench.run(5 * 60_000);
  expect(shown).toEqual([expect.stringMatching(/^mail since \S+ can be missing$/)]);
  const gaps = bench.service.gaps(SESSION).map(({ gap_id }) => gap_id);
  expect(gaps).toHaveLength(1);
  write.resolve();
  await bench.run(1_000);
  expect(saved).toEqual(gaps);
  expect(bench.service.gaps(SESSION)).toEqual([]);
  await mail.close(0);
});
