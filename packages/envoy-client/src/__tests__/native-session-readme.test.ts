import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import * as path from "node:path";
import { REVIEWER, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { openMail, type Store } from "../../test/native/readme-session-mail";
import type { SessionNews } from "../native/host";

const PACKAGE = path.resolve(import.meta.dir, "../..");
const text = (name: string) => readFileSync(path.join(PACKAGE, name), "utf-8");

test("the README's program is the file that the type check compiles", () => {
  const section = text("README.md").split("\n## Session mail\n")[1]?.split("\n## ")[0];
  expect(section?.match(/```ts\n([\s\S]*?)```/)?.[1]).toBe(
    text("test/native/readme-session-mail.ts")
  );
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
