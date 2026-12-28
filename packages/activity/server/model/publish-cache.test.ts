import { expect, test } from "bun:test";
import type { Sources } from "../sources/types";
import { openModel, publishCacheKiB, type RefreshStep } from "./index";

const signal = () => new AbortController().signal;

function source(): Sources {
  return {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
}

test("a publish runs with the larger page cache, and the connection's cache is back to its resting size after a publish and after a failed one", async () => {
  const model = openModel(":memory:");
  const cacheSize = () =>
    model.db.query<{ cache_size: number }, []>("PRAGMA main.cache_size").get()?.cache_size;
  const resting = cacheSize();
  const seen: (number | undefined)[] = [];
  const watch: RefreshStep = {
    surface: "watch",
    async prepare() {
      return () => {
        seen.push(cacheSize());
        return undefined;
      };
    },
  };
  try {
    await model.refresh(source(), { from: 0, to: 100, observedAt: 200 }, signal(), [watch]);
    expect(seen).toEqual([-publishCacheKiB]);
    expect(cacheSize()).toBe(resting);
    const move = (operation: string) => {
      if (operation === "publishing the generation")
        model.db.run("UPDATE generation SET id = 'moved'");
    };
    await expect(
      model.refresh(source(), { from: 20, to: 120, observedAt: 300 }, signal(), [watch], {
        onOperation: move,
      })
    ).rejects.toThrow("Activity refresh failed while publishing the generation.");
    expect(seen).toEqual([-publishCacheKiB]);
    expect(cacheSize()).toBe(resting);
  } finally {
    model.close();
  }
});
