import { afterEach, expect, test } from "bun:test";

import { changesHeads, headingAt, lineFoot } from "./heading-line";

/**
 * Which group the heading line under the view row names (design part 5, `headingAt`): the group
 * whose own first line has scrolled under the row, so the group whose rows are at the top of the
 * column; none at a cold load, where the first group's first line stands in its own place; and
 * the next group's first line pushing the line up as it comes under it. Each case gives the tops
 * of the groups' first lines in the window, in reading order, under a row whose lower edge is at
 * 100 px, and a line 36 px tall.
 */

/** The line's choice over groups `ids` whose first lines stand at `tops`. */
function named(ids: readonly string[], tops: readonly number[]) {
  return headingAt({
    count: ids.length,
    edge: 100,
    height: 36,
    idAt: (index) => ids[index],
    topAt: (index) => tops[index] ?? Number.POSITIVE_INFINITY,
  });
}

test("at a cold load, where the first group's first line stands below the row, the line names nothing", () => {
  expect(named(["r1", "r2", "r3"], [300, 900, 1500])).toBeUndefined();
});

test("the line names the group whose first line has scrolled under the row, or stands at its edge", () => {
  expect(named(["r1", "r2", "r3"], [-500, 40, 700])).toEqual({ id: "r2", push: 0 });
  expect(named(["r1", "r2", "r3"], [-500, 100, 700])).toEqual({ id: "r2", push: 0 });
  expect(named(["r1", "r2", "r3"], [-1500, -900, -10])).toEqual({ id: "r3", push: 0 });
});

test("the next group's first line pushes the line up by as far as it has come under it", () => {
  // r2's first line is 20 px below the row, 16 px inside the 36 px line naming r1.
  expect(named(["r1", "r2", "r3"], [-500, 120, 700])).toEqual({ id: "r1", push: -16 });
  expect(named(["r1", "r2", "r3"], [-500, 136, 700])).toEqual({ id: "r1", push: 0 });
});

test("consecutive first lines of one group are that group, which the next group's pushes", () => {
  // The checks that serve no statement each start their group, the first of them its line.
  const ids = ["r1", "no-statement", "no-statement", "no-statement", "r2"];
  expect(named(ids, [-900, -300, -200, 110, 400])).toEqual({ id: "no-statement", push: 0 });
  expect(named(ids, [-900, -300, -200, -100, 110])).toEqual({ id: "no-statement", push: -26 });
});

/**
 * The heading line hangs from the view row's padding box, which ends above the row's 1 px rule,
 * and stands 1 px over the rule (`-mt-px`), so it begins 2 px above the row's foot. A group brought
 * to the top of the column stands at the foot, which is where the page puts what it scrolls to
 * (`scroll-padding-top` is the row's whole height); measured from the hanger's top the line named
 * no group at the foot, 2 px under that edge, so a press on a part's link in Decisions' header, and
 * on a line of a view's index, left the group at the top and the line naming none. The edge is the
 * foot, and the line's height is what it reaches below the foot. The row stands at 100 px here, its
 * rule from 99 to 100, and the hanger at 98.
 */
test("a group at the view row's foot is the group the line names, though the line begins 2 px above the foot", () => {
  const row = document.createElement("div");
  const hanger = document.createElement("div");
  row.append(hanger);
  row.getBoundingClientRect = () => new DOMRect(0, 48, 300, 52);
  hanger.getBoundingClientRect = () => new DOMRect(0, 98, 300, 45);
  const { foot, hang } = lineFoot(hanger);
  expect(foot, "the foot is the row's lower edge").toBe(100);
  expect(hang, "the line begins this far above the foot").toBe(2);
  const at = (top: number) =>
    headingAt({
      count: 2,
      edge: foot,
      height: 45 - hang,
      idAt: (index) => ["r1", "r2"][index],
      topAt: (index) => [top, 900][index] ?? Number.POSITIVE_INFINITY,
    });
  expect(at(100)?.id, "a group landed at the foot is the group the line names").toBe("r1");
  // From the hanger's own top, the edge the page measured before, it is named by none.
  expect(
    headingAt({
      count: 2,
      edge: 98,
      height: 45,
      idAt: (index) => ["r1", "r2"][index],
      topAt: (index) => [100, 900][index] ?? Number.POSITIVE_INFINITY,
    })
  ).toBeUndefined();
  // The next group pushes the line by the same distance it did: its first line is 41 px under
  // the foot, which is 2 px inside the 45 px line that begins at 98.
  expect(
    headingAt({
      count: 2,
      edge: foot,
      height: 45 - hang,
      idAt: (index) => ["r1", "r2"][index],
      topAt: (index) => [-500, 141][index] ?? Number.POSITIVE_INFINITY,
    })
  ).toEqual({ id: "r1", push: -2 });
});

/**
 * Which changes of the page make the heading line search it for the heads of its groups again
 * (`changesHeads`): not one inside the Contents pane, and not one inside the box of a row's
 * editor, which draws its document a batch of blocks at a time; any other, such as a row drawn
 * or removed, does. The page here is two rows, the first with its editor's box, and the pane
 * beside them.
 */
function aPage() {
  document.body.innerHTML = `
    <div data-issue-page>
      <div data-testid="issue-contents"><a id="entry">An entry</a></div>
      <div role="tree">
        <div data-node-row aria-level="1" id="row">
          <div data-editor-box id="box"><div class="ProseMirror" id="blocks"><p id="block"></p></div></div>
        </div>
        <div data-node-row aria-level="1" id="next"></div>
      </div>
    </div>`;
  /** The changes `MutationObserver` reports for the elements named, in order. */
  return (...ids: string[]) =>
    ids.map((id) => {
      const target = document.getElementById(id);
      if (target === null) throw new Error(`The page draws no #${id}.`);
      return { target };
    });
}

afterEach(() => {
  document.body.innerHTML = "";
});

test("a change among the page's rows has the heads searched for again", () => {
  const changes = aPage();
  expect(changesHeads(changes("row"))).toBe(true);
  expect(changesHeads(changes("next"))).toBe(true);
});

test("a change inside the Contents pane does not", () => {
  expect(changesHeads(aPage()("entry"))).toBe(false);
});

test("a batch of changes inside a row's editor box does not, whatever block they are in", () => {
  const changes = aPage();
  expect(changesHeads(changes("blocks", "blocks", "block", "box"))).toBe(false);
});

test("a batch that holds one change outside the box does, wherever it stands in the batch", () => {
  const changes = aPage();
  expect(changesHeads(changes("blocks", "blocks", "row"))).toBe(true);
  expect(changesHeads(changes("next", "blocks"))).toBe(true);
});
