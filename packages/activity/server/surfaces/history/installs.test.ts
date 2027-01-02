import { expect, test } from "bun:test";
import { changeOf, productionPrograms, readDeploys } from "./installs";

const legion = "https://github.com/cybermonklabs/legion";
const run = (id: string) => `${legion}/actions/runs/${id}`;
const deployRows = [
  ["dispatch", "92451087c514bb92c0cb676206800bc73ef78b21", "2026-12-31T23:36:00Z", run("1")],
  ["legion-aengenvs", "6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865", "2026-12-25T04:08:01Z", run("2")],
  ["legion-bet", "79c14330bdaa6bed6dd61445f63710238835a4fd", "2026-12-26T22:14:55Z", run("3")],
  [
    "legion-infra",
    "51548a1481a9bc60737e8ade8cec76772c53eba1",
    "2026-12-30T09:57:01.535Z",
    run("4"),
  ],
  ["legion-linux", "6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865", "2026-12-25T04:08:01Z", run("2")],
  ["legion-ossv", "79c14330bdaa6bed6dd61445f63710238835a4fd", "2026-12-26T06:34:48Z", run("5")],
  ["legion-sandbox", "7a5969af083f634b7d189a758c6760cabd0dbead", "2026-12-25T04:08:01Z", run("2")],
  ["legion-smoke", "af2e0f8545044c2cd0e6648b43bbc5961682c943", "2026-12-22T13:36:57Z", run("6")],
  ["legion-vlx", "e733f18502229479d79344f5667a64eaf1cb788e", "2026-12-31T02:58:42.963Z", run("7")],
];
const deploys = {
  repo: "cybermonklabs/legion",
  deploys: deployRows.map(([program, commit, deployed_at, url]) => ({
    program,
    commit,
    deployed_at,
    url,
  })),
};

test("production is the six Legion programs that run real work, not the sandbox, smoke or Dispatch", async () => {
  expect(productionPrograms).toEqual([
    "legion-linux",
    "legion-aengenvs",
    "legion-ossv",
    "legion-bet",
    "legion-infra",
    "legion-vlx",
  ]);
  const paths: string[] = [];
  const builds = await readDeploys(async (path) => {
    paths.push(path);
    return deploys;
  }, "cybermonklabs/legion");
  expect(paths).toEqual(["/api/v1/deploys?repo=cybermonklabs%2Flegion"]);
  expect(builds.map((build) => build.program).sort()).toEqual([...productionPrograms].sort());
});

test("a reply without a list of deploys, or with a deploy that has no commit, is refused", async () => {
  await expect(readDeploys(async () => ({ repo: "x" }), "cybermonklabs/legion")).rejects.toThrow(
    "did not parse"
  );
  const noCommit = { deploys: [{ ...deploys.deploys[1], commit: "" }] };
  await expect(readDeploys(async () => noCommit, "cybermonklabs/legion")).rejects.toThrow(
    "did not parse"
  );
});

// Fails if a deploy Dispatch records with no link gets an empty link, which no row may have.
test("a deploy with no link of its own links to its commit", async () => {
  const [row] = deploys.deploys;
  const builds = await readDeploys(
    async () => ({
      deploys: [
        { ...row, program: "legion-ossv", url: null },
        { ...row, program: "legion-bet", url: "" },
      ],
    }),
    "cybermonklabs/legion"
  );
  expect(builds.map((build) => build.href)).toEqual([
    `${legion}/commit/${row?.commit}`,
    `${legion}/commit/${row?.commit}`,
  ]);
});

test("a done record names a change when it is a pull request or a release on GitHub", () => {
  expect(changeOf(`${legion}/pull/9565`)).toEqual({
    repository: "cybermonklabs/legion",
    pull: 9565,
  });
  expect(changeOf(`${legion}/releases/tag/legion-v31.0.0`)).toEqual({
    repository: "cybermonklabs/legion",
    tag: "legion-v31.0.0",
  });
  expect(changeOf(`${legion}/issues/9565`)).toBeNull();
  expect(changeOf("https://dispatch.example/issues/INFRA-3570/comments/6905a5ff")).toBeNull();
});
