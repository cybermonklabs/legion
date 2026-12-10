/** Which artifacts `e2e/tools/shard-weights.ts` reads. The names a run's merged report is uploaded
 *  under (`reportArtifactNames`), read off the upload steps of small workflow files of the test's
 *  own under `fixtures/shard-weights-workflows/`: `both` holds both upload steps, `missing-step`
 *  lacks the merge job's, and `unknown-expression` names ci.yaml's artifact by an expression the
 *  tool does not read. And for a run `--run` names, which artifact it reads under those names, or
 *  why it refuses the run (`namedArtifactOf`), over GitHub's answers under
 *  `fixtures/shard-weights-run/`: the `dispatch-browser-report-1` artifacts of a full-lane run
 *  and a pull-request-lane run, and the full-lane run's own answer. */
import { expect, mock, test } from "bun:test";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { namedArtifactOf, reportArtifactNames } from "../tools/shard-weights";
import runAnswer from "./fixtures/shard-weights-run/run-46005406939.json";
import activeAnswer from "./fixtures/shard-weights-run/run-46005406939-artifacts.json";
import emptyAnswer from "./fixtures/shard-weights-run/run-46048358172-artifacts.json";

/** The fixture workflow files, one directory for each set. */
const workflowSets = fileURLToPath(new URL("./fixtures/shard-weights-workflows", import.meta.url));

/** The names `both`'s two upload steps give on a run's first attempt: ci.yaml's own, and the called
 *  workflow's with the `job` input its caller passes. */
const ciName = "ci-merged-report-1";
const nightlyName = "nightly-browser-merged-report-1";

const [activeArtifact] = activeAnswer.artifacts;

/** The first capture with its one artifact's name changed to `name`, and `change` made to it: no
 *  run had uploaded under a fixture's name, and when inspected, live GitHub Actions held neither
 *  an artifact whose `workflow_run` is null nor an expired dispatch-browser-report-1 artifact. */
function answerUnder(
  name: string,
  change: { readonly expired?: boolean; readonly workflow_run?: null } = {}
) {
  if (activeArtifact === undefined) throw new Error("the captured run lists no active artifact");
  return { ...activeAnswer, artifacts: [{ ...activeArtifact, name, ...change }] };
}

test("each name is read off its upload step, on a run's first attempt", () => {
  expect(reportArtifactNames(join(workflowSets, "both"))).toEqual([ciName, nightlyName]);
});

test("a workflow whose upload step is missing is refused, naming the file and the step", () => {
  const directory = join(workflowSets, "missing-step");
  expect(() => reportArtifactNames(directory)).toThrow(
    `${join(directory, "dispatch-browser.yaml")} has no step with the id merged-report in its ` +
      "job merge"
  );
});

test("a name that holds an expression the tool does not read is refused, naming the file, the step and the expression", () => {
  const directory = join(workflowSets, "unknown-expression");
  expect(() => reportArtifactNames(directory)).toThrow(
    `${join(directory, "ci.yaml")}, job browser-report, step merged-report: its name ` +
      `ci-merged-report-\${{ github.run_id }}-\${{ github.run_attempt }} holds ` +
      `\${{ github.run_id }}, an expression the tool does not read`
  );
});

test("an artifact under the nightly's name that names its workflow run is read at that run's commit, without the run's own answer", () => {
  const runAnswerOf = mock(() => runAnswer);
  expect(
    namedArtifactOf(
      46005406939,
      [
        [ciName, emptyAnswer],
        [nightlyName, answerUnder(nightlyName)],
      ],
      runAnswerOf
    )
  ).toEqual({
    commit: "480dd5d418bb723d963c83e62504b328cfb96d18",
    id: 15201889647,
    run: 46005406939,
  });
  expect(runAnswerOf).not.toHaveBeenCalled();
});

test("an artifact under ci.yaml's name that names its workflow run is read at that run's commit, without the run's own answer", () => {
  const runAnswerOf = mock(() => runAnswer);
  expect(
    namedArtifactOf(
      46005406939,
      [
        [ciName, answerUnder(ciName)],
        [nightlyName, emptyAnswer],
      ],
      runAnswerOf
    )
  ).toEqual({
    commit: "480dd5d418bb723d963c83e62504b328cfb96d18",
    id: 15201889647,
    run: 46005406939,
  });
  expect(runAnswerOf).not.toHaveBeenCalled();
});

test("a run whose answers list no artifact under either name, as a pull-request-lane run's, is refused, naming both", () => {
  expect(
    namedArtifactOf(
      46048358172,
      [
        [ciName, emptyAnswer],
        [nightlyName, emptyAnswer],
      ],
      () => runAnswer
    )
  ).toEqual({
    refusal:
      `run 46048358172 has no ${ciName} or ${nightlyName} artifact: name a full-lane run whose ` +
      "first attempt uploaded its merged report",
  });
});

test("an artifact whose workflow_run is null is read at the commit of the run's own answer", () => {
  const runAnswerOf = mock(() => runAnswer);
  expect(
    namedArtifactOf(
      46005406939,
      [
        [ciName, emptyAnswer],
        [nightlyName, answerUnder(nightlyName, { workflow_run: null })],
      ],
      runAnswerOf
    )
  ).toEqual({
    commit: runAnswer.head_sha,
    id: 15201889647,
    run: 46005406939,
  });
  expect(runAnswerOf).toHaveBeenCalledTimes(1);
});

test("a run whose every listed artifact has expired is refused", () => {
  expect(
    namedArtifactOf(
      46005406939,
      [
        [ciName, emptyAnswer],
        [nightlyName, answerUnder(nightlyName, { expired: true })],
      ],
      () => runAnswer
    )
  ).toEqual({
    refusal: `run 46005406939's ${nightlyName} artifact has expired: name a newer full-lane run`,
  });
});
