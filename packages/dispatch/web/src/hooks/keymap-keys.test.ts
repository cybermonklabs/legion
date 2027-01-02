import { expect, test } from "bun:test";

import { NO_PERSON_KEYS } from "./keymap-catalogue";
import { readPersonKeys, storedWithActionKeys } from "./keymap-keys";

test("stored keys keep each catalogue action's list of keys the registry can read, and drop everything else", () => {
  expect(
    readPersonKeys(
      JSON.stringify({
        "global.create": ["n", "Shift+N"],
        "global.help": [],
        "global.search": ["Hyper+k"],
        "global.go-inbox": "g i",
        "inbox.gone": ["x"],
        "global.go-agents": ["g a", 3],
      })
    )
  ).toEqual({ "global.create": ["n", "Shift+N"], "global.help": [] });
  for (const stored of [null, "", "not json", "[]", "null", '"n"']) {
    expect(readPersonKeys(stored)).toBe(NO_PERSON_KEYS);
  }
});

test("a key stored twice for one action is kept once", () => {
  expect(readPersonKeys(JSON.stringify({ "global.create": ["n", "Shift+N", "n"] }))).toEqual({
    "global.create": ["n", "Shift+N"],
  });
});

test("a change that puts back an action's default keys forgets the action, and any other change is kept", () => {
  const changed = storedWithActionKeys(null, "global.create", ["n"]);
  expect(readPersonKeys(changed)).toEqual({ "global.create": ["n"] });
  expect(JSON.parse(storedWithActionKeys(changed, "global.create", ["c"]))).toEqual({});
  expect(JSON.parse(storedWithActionKeys(changed, "global.create", undefined))).toEqual({});
  expect(JSON.parse(storedWithActionKeys(changed, "global.help", []))).toEqual({
    "global.create": ["n"],
    "global.help": [],
  });
});

test("a change, a removal and a reset of one action keep an entry this version does not know", () => {
  const stored = JSON.stringify({ "global.create": ["n"], "inbox.from-a-later-version": ["z"] });
  expect(JSON.parse(storedWithActionKeys(stored, "global.help", ["h"]))).toEqual({
    "global.create": ["n"],
    "global.help": ["h"],
    "inbox.from-a-later-version": ["z"],
  });
  expect(JSON.parse(storedWithActionKeys(stored, "global.go-inbox", []))).toEqual({
    "global.create": ["n"],
    "global.go-inbox": [],
    "inbox.from-a-later-version": ["z"],
  });
  expect(JSON.parse(storedWithActionKeys(stored, "global.create", undefined))).toEqual({
    "inbox.from-a-later-version": ["z"],
  });
});
