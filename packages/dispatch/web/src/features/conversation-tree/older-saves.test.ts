import { afterEach, expect, test } from "bun:test";

import { tick } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import { POST_PAUSE_MS, resetTreeLineStores } from "./tree-line-store";
import { heard, OLD, onIssue, openSaved, SAVED, type Server } from "./tree-tab-fixtures";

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

test("1a. a pause save hangs, the person empties the post and leaves, writes newer words in another tab, and the first save lands last", () =>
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

test("1b. the same, with a reload of the one tab in place of a second tab", () =>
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

test("1c. a pause stores words, another page of the same person puts the words from before back, and the next pause does not write over them", () =>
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

test("1d. the first try of a pause save is on its way but lost to the page, a gateway refuses its second try before the server looks up the key, and the first try lands after the newer words", () =>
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
