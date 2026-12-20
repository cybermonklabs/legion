/** Job: bun test cannot say which commits the census compares when CI runs it, so these rows run
 *  `e2e/tools/census/census.ts` in scratch git repositories with the environment of a CI run.
 *
 *  `CENSUS_BASE` names the base. On a `pull_request` run the checkout is GitHub's merge ref, the
 *  base is the merge base of the pull request's head with `main`, and the baselines compared with
 *  it are the head commit's, not the merge ref's. One row clones one commit deep, as CI checks a
 *  repository out, so the merge base is read the way a shallow checkout reads it.
 */

import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";

import { rowLimit } from "./bounded-subprocess";
import {
  baselineFile,
  censusCommand,
  cleanSpec,
  cleanText,
  noDeclaration,
  plantedLine,
  plantedSpec,
} from "./census-command";

const { scratch, withoutGit, rowEnvironment, inRepo, started, commit, census } =
  censusCommand("census-base");

test.skipIf(withoutGit)(
  "CENSUS_BASE names the commit the head's baseline is compared with",
  async () => {
    const repo = await started({});
    const first = await commit(repo, { [cleanSpec]: cleanText, [baselineFile]: "" });
    const second = await commit(repo, {
      [plantedSpec]: noDeclaration,
      [baselineFile]: plantedLine,
    });

    const against = await census(repo, [], { ...repo.env, CENSUS_BASE: first });
    expect(against.out).toContain("added entry");
    expect(against.out).toContain(plantedSpec);
    expect(against.code).toBe(1);

    const itself = await census(repo, ["--base", second]);
    expect(itself.out).not.toContain("added entry");
  },
  rowLimit("short", "short", "short", "short", "short", "short", "short", "short")
);

test.skipIf(withoutGit)(
  "a pull_request run reads the merge base with main, and the pull request head's baselines",
  async () => {
    const source = await started({});
    const forkBase = await commit(source, { [cleanSpec]: cleanText, [baselineFile]: "" });

    // The pull request adds the planted spec and its baseline line.
    await inRepo(source, ["checkout", "-q", "-b", "pull-request", forkBase]);
    const prHead = await commit(source, {
      [plantedSpec]: noDeclaration,
      [baselineFile]: plantedLine,
    });

    // Main moves on, with a spec of its own and no baseline line.
    await inRepo(source, ["checkout", "-q", "main"]);
    const mainTip = await commit(source, { "packages/dispatch/e2e/later.e2e.ts": cleanText });

    // GitHub's merge ref: main's tip with the pull request merged into it.
    await inRepo(source, ["checkout", "-q", "-b", "merge-ref"]);
    await inRepo(source, ["merge", "--no-ff", "-q", "-m", "merge", prHead]);

    const origin = join(scratch("origin"), "origin.git");
    await inRepo(source, ["clone", "-q", "--bare", source.root, origin]);

    // A clone one commit deep of the merge ref, as CI checks a pull request out.
    const checkout = { root: scratch("checkout"), env: rowEnvironment() };
    await inRepo(checkout, [
      "clone",
      "-q",
      "--depth=1",
      "--branch",
      "merge-ref",
      `file://${origin}`,
      "work",
    ]);
    const work = { root: join(checkout.root, "work"), env: checkout.env };
    const eventPath = join(checkout.root, "event.json");
    writeFileSync(eventPath, JSON.stringify({ pull_request: { head: { sha: prHead } } }), "utf8");

    // With no event, the base is the merge base of the checked-out merge ref with main, which is
    // main's tip, and the baseline compared with it is the checked tree's.
    const noEvent = await census(work, []);
    expect(noEvent.out).toContain(`base: ${mainTip} `);
    expect(noEvent.out).toContain("head: the checked tree ");

    // With the event, the base is where the pull request forked from main, and the baselines
    // compared with it are the pull request head's.
    const asPullRequest = await census(work, [], {
      ...work.env,
      GITHUB_EVENT_NAME: "pull_request",
      GITHUB_EVENT_PATH: eventPath,
    });
    expect(asPullRequest.out).toContain(`base: ${forkBase} `);
    expect(asPullRequest.out).toContain(`head: ${prHead} `);
    expect(asPullRequest.out).toContain("added entry");
    expect(asPullRequest.code).toBe(1);
  },
  rowLimit(
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short"
  )
);
