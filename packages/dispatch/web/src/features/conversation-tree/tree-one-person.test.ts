import { afterEach, expect, test } from "bun:test";

import { tick } from "../../__tests__/fake-clock";
import { resetTreeLineStores } from "./tree-line-store";
import {
  heard,
  KINDS,
  onIssue,
  openSaved,
  settleAll,
  shownIn,
  storedText,
} from "./tree-tab-fixtures";

const OLDER = "The older words.";
const NEWER = "The NEWER words.";

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

for (const kind of KINDS) {
  for (const hears of [false, true]) {
    test(`one person's newer words in a saved ${kind}, written in a second tab half a second after the first tab's save is answered and before that tab reads the tree again, are stored, and no tab shows a note${hears ? "; the second tab heard the answer" : ""}`, () =>
      onIssue(async (server, tab) => {
        const [early, late] = [tab(), tab()];
        const key = openSaved(early);
        early.write(key, OLDER);
        heard();
        await tick(5);
        expect(storedText(server)).toEqual([OLDER]);
        if (hears) heard();
        await tick(500);
        openSaved(late);
        late.write(key, NEWER);
        heard();
        await settleAll(server, [early, late]);
        expect(storedText(server)).toEqual([NEWER]);
        expect(shownIn([early, late], key)).toEqual([
          { failed: undefined, text: NEWER },
          { failed: undefined, text: NEWER },
        ]);
      }, kind));
  }
}
