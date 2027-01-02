// The service end to end, the core property: an answer's stdout, stderr and exit status equal, byte for byte, the CLI's
// own on a fresh full index of the commit the answer names, and differ from those on the index of that commit's parent.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { ARGVS, answerOf, assertCleanLogs, LEGION, startService } from "./service-setup.mjs";

let s;
before(async () => {
  s = await startService();
});
after(() => s.stop());

test("core property: each answer at a ready commit equals the CLI on a fresh index of that commit, not of its parent", async () => {
  const { c2, c3 } = s.up.commits;
  // Both builds and both references run at once; each commit's answers are asked once it answers one.
  const answersAt = (ref) =>
    s.until({ repo: LEGION, ref, argv: ["files"] }).then(() => s.untilAll({ repo: LEGION, ref }));
  const [atC2, atC3, answersC2, answersC3] = await Promise.all([
    s.reference(c2),
    s.reference(c3),
    answersAt(c2),
    answersAt(c3),
  ]);
  const differing = ARGVS.filter(
    (a) =>
      JSON.stringify(atC2.get(JSON.stringify(a))) !== JSON.stringify(atC3.get(JSON.stringify(a)))
  );
  assert.ok(differing.length >= 3, "the comparison tells c3's index from its parent c2's");
  for (const [commit, want, answers] of [
    [c2, atC2, answersC2],
    [c3, atC3, answersC3],
  ]) {
    ARGVS.forEach((argv, i) => {
      assert.equal(answers[i].body.commit, commit);
      assert.deepEqual(
        answerOf(answers[i].body),
        want.get(JSON.stringify(argv)),
        `${argv.join(" ")} at ${commit}`
      );
    });
  }
});

test("no token, query text, symbol, path or source appears in the service's logs or the Jobs' output", () => {
  assertCleanLogs(s);
});
