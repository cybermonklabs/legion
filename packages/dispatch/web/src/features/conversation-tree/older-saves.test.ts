import { afterEach, expect, test } from "bun:test";

import { tick } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import { POST_PAUSE_MS, resetTreeLineStores } from "./tree-line-store";
import { heard, KINDS, OLD, onIssue, openSaved, SAVED, type Server } from "./tree-tab-fixtures";

const OLDER = "Older words.";
const NEWER = "Newer words.";

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

const wait = (ms: number) => tick(ms, ms);
const stored = (server: Server) => server.rows.get(SAVED)?.text;
const storeElsewhere = (server: Server, text: string) => {
  const row = server.rows.get(SAVED);
  if (row === undefined) throw new Error("the saved row is on the server");
  row.text = text;
  row.revision += 1;
};

test("a pause save hangs, the person empties the post and leaves, writes newer words in another tab, and the first save lands last", () =>
  onIssue(async (server, tab) => {
    const slow = tab();
    const next = tab();
    const key = openSaved(slow);
    server.state.network = "hold";
    slow.type(key, OLDER);
    await wait(POST_PAUSE_MS);
    const late = server.held.shift();
    expect(late).toBeDefined();
    slow.write(key, "");
    heard();
    await tick(50);
    server.state.network = "up";
    openSaved(next);
    next.write(key, NEWER);
    heard();
    await tick(50);
    slow.read();
    next.read();
    next.store.drop([key]);
    await tick(1_000);
    late?.land();
    await tick(50);
    expect(stored(server)).toBe(NEWER);
  }, "post"));

test("the same, with a reload of the one tab in place of a second tab", () =>
  onIssue(async (server, tab) => {
    const first = tab();
    const key = openSaved(first);
    server.state.network = "hold";
    first.type(key, OLDER);
    await wait(POST_PAUSE_MS);
    const late = server.held.shift();
    expect(late).toBeDefined();
    first.write(key, "");
    first.close();
    server.state.network = "up";
    const again = tab();
    again.read();
    await tick(10_000, 1_000);
    openSaved(again);
    again.write(key, NEWER);
    await tick(50);
    again.read();
    again.store.drop([key]);
    late?.arrive();
    await tick(50);
    expect(stored(server)).toBe(NEWER);
  }, "post"));

test("a pause stores words, another page of the same person puts the words from before back, and the next pause does not write over them", () =>
  onIssue(async (server, tab) => {
    const only = tab();
    const key = openSaved(only);
    only.type(key, OLDER);
    await wait(POST_PAUSE_MS);
    expect(stored(server)).toBe(OLDER);
    only.type(key, NEWER);
    storeElsewhere(server, OLD);
    only.read();
    await wait(POST_PAUSE_MS);
    only.read();
    await tick(50);
    expect(stored(server)).toBe(OLD);
  }, "post"));

test("the first try of a pause save is on its way but lost to the page, a gateway refuses its second try before the server looks up the key, and the first try lands after the newer words", () =>
  onIssue(async (server, tab) => {
    const only = tab();
    const key = openSaved(only);
    server.state.network = "hold";
    only.type(key, OLDER);
    await wait(POST_PAUSE_MS);
    const late = server.held.shift();
    late?.lose();
    await tick(5);
    const gateway = Promise.withResolvers<never>();
    const send = api.send;
    Object.assign(api, { send: () => gateway.promise });
    await wait(2_100);
    Object.assign(api, { send });
    server.state.network = "up";
    only.write(key, NEWER);
    gateway.reject(
      new ApiError(403, { code: "FORBIDDEN", error: "No." }, undefined, undefined, true)
    );
    await tick(50);
    only.read();
    await tick(50);
    late?.arrive();
    only.read();
    await wait(60_000);
    expect(stored(server)).toBe(NEWER);
  }, "post"));

for (const kind of KINDS) {
  test(`the server refuses the older words of a ${kind} when they are sent again; the newer words are still sent`, () =>
    onIssue(async (server, tab) => {
      const only = tab();
      const key = openSaved(only);
      server.state.network = "cut";
      only.write(key, OLDER);
      await tick(100);
      server.state.network = "up";
      server.state.watch = ({ words }) => {
        server.state.refuse =
          words === OLDER ? new ApiError(400, { code: "INVALID", error: "No." }) : undefined;
      };
      only.write(key, NEWER);
      await tick(50);
      only.read();
      await wait(60_000);
      expect(stored(server)).toBe(NEWER);
    }, kind));
}

test("a pause save gets no answer, the row is empty when its retry is due, and the same words typed again are saved", () =>
  onIssue(async (server, tab) => {
    const only = tab();
    const key = openSaved(only);
    server.state.network = "cut";
    only.type(key, OLDER);
    await wait(POST_PAUSE_MS);
    await tick(5);
    only.type(key, "");
    server.state.network = "up";
    await wait(2_500);
    only.type(key, OLDER);
    only.leave(key);
    await wait(POST_PAUSE_MS);
    await wait(60_000);
    expect(stored(server)).toBe(OLDER);
  }, "post"));

test("after four attempts without an answer, newer words typed in the open post are stored at their own pause, not one pause later", () =>
  onIssue(async (server, tab) => {
    const only = tab();
    const key = openSaved(only);
    server.state.network = "cut";
    only.type(key, OLDER);
    await wait(POST_PAUSE_MS);
    for (const backoff of [2_100, 5_100, 10_100]) await wait(backoff);
    server.state.network = "up";
    only.type(key, NEWER);
    await wait(POST_PAUSE_MS);
    await tick(5);
    expect(stored(server)).toBe(NEWER);
  }, "post"));

for (const kind of ["post", "question"] as const) {
  test(`a ${kind} shows no note when the read already holds the person's newer words`, () =>
    onIssue(async (server, tab) => {
      const only = tab();
      const key = openSaved(only);
      server.state.network = "cut";
      only.write(key, OLDER);
      await tick(5);
      server.state.network = "up";
      storeElsewhere(server, NEWER);
      only.read();
      only.write(key, NEWER);
      await tick(5);
      only.read();
      await wait(120_000);
      expect(only.line(key)?.failed).toBeUndefined();
    }, kind));
}
