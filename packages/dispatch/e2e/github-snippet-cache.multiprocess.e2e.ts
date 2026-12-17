/** @stack real the shared GitHub file, ref and authority cache of two Dispatch processes behind
 *  the round-robin proxy, as verified OIDC readers sign in to it: every read either process asks
 *  the fake GitHub for is recorded there as it arrives, refused ones included, lifetimes are moved
 *  through the authoritative Postgres times rather than slept out, and repository, installation and
 *  authorization events are signed deliveries the real webhook listener of a
 *  `DISPATCH_E2E_GITHUB_EVENTS=1` run publishes on the stack's own JetStream to both processes,
 *  which reach Postgres through the notification relay (e2e/pg-notify-relay.ts) */
import { randomBytes, randomUUID } from "node:crypto";
import { setTimeout as sleep } from "node:timers/promises";
import type { BrowserContext, Locator, Page, Route } from "@playwright/test";

import { createComment, createIssue } from "./api";
import {
  changeFakeGithubUser,
  deleteFakeGithubRepo,
  expireFakeGithubAccessTokens,
  fakeGithubOAuth,
  holdFakeGithub,
  issuedGithubTokens,
  patchFakeGithubRepo,
  renameFakeGithubRepo,
  setFakeGithubRate,
} from "./fake-github-helpers";
import {
  ageGithubState,
  githubAccount,
  githubAction,
  githubAuthority,
  githubUsers,
  hours,
  linkThroughSettings,
  minutes,
  readSnippet,
  seedGithubLinking,
  settleCallback,
  startLink,
  tokenForms,
} from "./github-account";
import {
  appliedEffects,
  authorizationRevoked,
  failApplicationUntilReleased,
  installationEvent,
  intakeConsumers,
  notificationBlackout,
  postDelivery,
  reconnectListeners,
  repositoryEvent,
  repositoryTopic,
  republishWithoutDedupe,
  stackBusConnection,
  storedEnvelope,
  waitForApplied,
  waitForIntakeAck,
  waitForListener,
} from "./github-events";
import {
  blobOf,
  bothLines,
  branchHeadOf,
  drawLinks,
  linesOf,
  previewCounter,
  projectNaming,
  readerBrowser,
  readThroughBoth,
  redrawComment,
  resetProxyRequests,
  type Source,
  seedSources,
  snippetAnswersHandled,
  snippetRequests,
  snippetUpstreams,
  tenToTwelve,
  twentyLinks,
  watchDrawnSnippets,
  watchSnippetAnswers,
  withReads,
} from "./github-snippet-sources";
import { isLiveSocket } from "./live-socket-watch";
import { restoreProcesses, startProcess, stopProcess } from "./process-control";
import { sql } from "./psql";
import { expandedComment } from "./reference-surfaces";
import { expect, test } from "./test";
import { dispatchOrigin, verifiedPeople } from "./verified-identity";

const seconds = (count: number) => count * 1_000;
const versions = [1, 2] as const;

/** Holds both processes' answers to the snippet route's read of `source` to lines 10 to 12, or to
 *  none, through `version`. */
async function expectBoth(
  context: BrowserContext,
  source: Source,
  version: 1 | 2,
  want: "lines" | "none",
  what: string,
  options: { readonly ref?: string } = {}
): Promise<void> {
  const wanted = want === "lines" ? tenToTwelve : null;
  expect(await bothLines(context, source, version, options), `${what}, /api/v${version}`).toEqual([
    wanted,
    wanted,
  ]);
}

/** A link to lines 10 to 12 of `source`'s first file at its pinned commit. */
function linkOf(source: Source): string {
  return `https://github.com/${source.repo}/blob/${source.commit}/${source.paths[0]}#L10-L12`;
}

/** The latest sequence of an access token the fake GitHub issued `login`. */
async function latestToken(login: string): Promise<number> {
  return Math.max(
    0,
    ...(await fakeGithubOAuth()).access_tokens
      .filter((token) => token.login === login)
      .map((token) => token.sequence)
  );
}

/** A cold PUBLIC and a cold linked-PRIVATE source, each named by a project of Alice's, with Alice's
 *  GitHub account linked and permitted the PRIVATE one: the two sources every budget row measures
 *  from its first cold request. */
async function coldBudgetSources(page: Page, label: string) {
  const sources = await seedSources([
    { label: `${label}-public`, visibility: "PUBLIC" },
    { label: `${label}-private`, visibility: "PRIVATE" },
  ]);
  const projects: string[] = [];
  for (const source of sources) projects.push(await projectNaming(source.repo, "alice"));
  await seedGithubLinking([
    withReads(
      githubUsers.alice,
      sources.map((source) => source.repo)
    ),
  ]);
  await linkThroughSettings(page, githubUsers.alice);
  return sources.map((source, index) => ({ project: projects[index] ?? "", source }));
}

// SLOW(>=2s): draws twenty cold snippets of a PUBLIC and a linked PRIVATE source, then reads twenty more ranges in turn.
test("round-robin twenty ranges share two branch reads", async ({ page }) => {
  for (const { project, source } of await coldBudgetSources(page, "twenty")) {
    await test.step(source.repo, async () => {
      // Counting starts before the source's first request: nothing has read it yet, so every
      // file, visibility, proof and refused attempt the twenty ranges cost is counted.
      const counter = await previewCounter(source.repo);
      await resetProxyRequests();
      await drawLinks(
        page,
        project,
        twentyLinks(source, () => "main")
      );
      expect(
        new Set(await snippetUpstreams()),
        "the processes that served the page's concurrent reads"
      ).toEqual(new Set(["a", "b"]));
      await resetProxyRequests();
      for (let index = 0; index < 20; index++) {
        const from = 2 + index;
        const version = index % 2 === 0 ? 1 : 2;
        const read = await readSnippet(
          page.context(),
          source.repo,
          { blob: blobOf("main", source.paths[index % 2] ?? ""), from, to: from + 3 },
          { version }
        );
        expect(read.status, `range ${from} through /api/v${version}`).toBe(200);
        expect(read.lines, `range ${from} through /api/v${version}`).toEqual(
          linesOf(from, from + 3)
        );
        expect(read.commit, "the commit main names").toBe(source.branchHead);
      }
      expect(
        new Set(await snippetUpstreams()),
        "the processes that served the sequential reads"
      ).toEqual(new Set(["a", "b"]));
      const reads = await counter.reads();
      expect(
        reads.length,
        "GitHub requests of forty cold ranges in two files at main"
      ).toBeGreaterThan(0);
      expect(
        reads.length,
        `GitHub requests of forty cold ranges in two files at main: ${JSON.stringify(reads)}`
      ).toBeLessThanOrEqual(2);
    });
  }
});

// SLOW(>=2s): draws twenty cold snippets half at main and half at its commit, for both sources, then reads twenty more.
test("round-robin mixed branch and commit forms cost at most four reads", async ({ page }) => {
  for (const { project, source } of await coldBudgetSources(page, "mixed")) {
    await test.step(source.repo, async () => {
      const counter = await previewCounter(source.repo);
      // Links 0, 1, 4, 5, … at main and 2, 3, 6, 7, … at the commit main names: each file at both refs.
      const refOf = (index: number) =>
        Math.floor(index / 2) % 2 === 0 ? "main" : source.branchHead;
      await resetProxyRequests();
      await drawLinks(page, project, twentyLinks(source, refOf));
      expect(
        new Set(await snippetUpstreams()),
        "the processes that served the page's concurrent reads"
      ).toEqual(new Set(["a", "b"]));
      const drawn = await counter.reads();
      expect(drawn.length, "GitHub requests of twenty cold mixed-form ranges").toBeGreaterThan(0);
      expect(
        drawn.length,
        `GitHub requests of twenty cold mixed-form ranges: ${JSON.stringify(drawn)}`
      ).toBeLessThanOrEqual(4);
      const files = drawn.filter((read) => read.kind === "file");
      const allowed = source.paths.flatMap((path) => [
        blobOf("main", path),
        blobOf(source.branchHead, path),
      ]);
      expect(
        files.every((read) => read.blob !== undefined && allowed.includes(read.blob)),
        JSON.stringify(files)
      ).toBe(true);
      expect(new Set(files.map((read) => read.blob)).size, "a blob GitHub was asked twice").toBe(
        files.length
      );

      await resetProxyRequests();
      for (let index = 0; index < 20; index++) {
        const from = 2 + index;
        const read = await readSnippet(
          page.context(),
          source.repo,
          { blob: blobOf(refOf(index), source.paths[index % 2] ?? ""), from, to: from + 2 },
          { version: index % 2 === 0 ? 2 : 1 }
        );
        expect(read.lines, `sequential mixed range ${from}`).toEqual(linesOf(from, from + 2));
      }
      expect(
        new Set(await snippetUpstreams()),
        "the processes that served the sequential reads"
      ).toEqual(new Set(["a", "b"]));
      expect(await counter.reads(), "GitHub requests after the sequential mixed ranges").toEqual(
        drawn
      );
    });
  }
});

// SLOW(>=2s): draws twenty cold snippets at main, twenty at its commit, then the commit page again, for both sources.
test("resolved commit and second commit draw cost no further reads", async ({ page }) => {
  for (const { project, source } of await coldBudgetSources(page, "resolved")) {
    await test.step(source.repo, async () => {
      const counter = await previewCounter(source.repo);
      await drawLinks(
        page,
        project,
        twentyLinks(source, () => "main")
      );
      const branchReads = await counter.reads();
      expect(branchReads.length, "GitHub requests of twenty cold ranges at main").toBeGreaterThan(
        0
      );
      expect(
        branchReads.length,
        `GitHub requests of twenty cold ranges at main: ${JSON.stringify(branchReads)}`
      ).toBeLessThanOrEqual(2);

      await resetProxyRequests();
      const atCommit = await drawLinks(
        page,
        project,
        twentyLinks(source, () => source.branchHead)
      );
      expect(await counter.reads(), "GitHub requests of the commit main resolved to").toEqual(
        branchReads
      );
      await page.reload();
      const again = await expandedComment(page, atCommit.comment);
      await expect(again.locator("figure[data-github-snippet]")).toHaveCount(20);
      expect(
        new Set(await snippetUpstreams()),
        "the processes that served the commit draws"
      ).toEqual(new Set(["a", "b"]));
      for (const version of versions) {
        await expectBoth(
          page.context(),
          source,
          version,
          "lines",
          "the resolved commit on both processes",
          {
            ref: source.branchHead,
          }
        );
      }
      expect(await counter.reads(), "GitHub requests after the second commit draw").toEqual(
        branchReads
      );
    });
  }
});

// SLOW(>=2s): links two GitHub users, draws twenty cold private snippets as Alice, then as Bob.
test("another private reader needs one repository proof", async ({ page }) => {
  const alice = githubUsers.alice;
  const bob = githubUsers.bob;
  const [source] = await seedSources([{ label: "proof", visibility: "PRIVATE" }]);
  if (source === undefined) throw new Error("one source seeded");
  const project = await projectNaming(source.repo, "everyone");
  await seedGithubLinking([withReads(alice, [source.repo]), withReads(bob, [source.repo])]);
  await linkThroughSettings(page, alice);
  // Alice's first page of the cold source is measured as every cold page is.
  const aliceCounter = await previewCounter(source.repo);
  await drawLinks(
    page,
    project,
    twentyLinks(source, () => source.commit)
  );
  const aliceReads = await aliceCounter.reads();
  expect(aliceReads.length, "GitHub requests of Alice's cold private page").toBeGreaterThan(0);
  expect(
    aliceReads.length,
    `GitHub requests of Alice's cold private page: ${JSON.stringify(aliceReads)}`
  ).toBeLessThanOrEqual(2);

  const counter = await previewCounter(source.repo);
  const bobBrowser = await readerBrowser(page, verifiedPeople.bob, bob);
  try {
    await resetProxyRequests();
    await drawLinks(
      await bobBrowser.newPage(),
      project,
      twentyLinks(source, () => source.commit)
    );
    expect(new Set(await snippetUpstreams()), "the processes that served Bob's page").toEqual(
      new Set(["a", "b"])
    );
    const proofs = (await counter.reads()).map(({ token }) => token);
    expect(
      proofs,
      "GitHub requests Bob's twenty ranges of warm private bytes cost: one, his own"
    ).toEqual([`user:${bob.id}`]);
    for (const version of versions) {
      await expectBoth(bobBrowser, source, version, "lines", "Bob's warm proof on both processes");
    }
    expect((await counter.reads()).length, "GitHub requests after Bob's proof is warm").toBe(1);
  } finally {
    await bobBrowser.close();
  }
});

/** Reads lines 10 to 12 of `source` at its pinned commit through Dispatch A and B at once (A
 *  through `apis[0]`, B through `apis[1]`) while the fake GitHub holds the repository's
 *  authority read, whichever transport carries it, and answers both reads, `[A's, B's]`, once
 *  the hold is released. The decision both reads stand on has run out, so while one process's
 *  recheck is held, with both reads at their processes, neither may have answered lines; a null,
 *  which serves nothing, may come at any time. After the release, the lines either answers stand
 *  on the decision that recheck made, nearly a day of validity, never on the expired one, which
 *  has none left. */
async function readsAcrossHeldRecheck(
  context: BrowserContext,
  source: Source,
  apis: readonly [1 | 2, 1 | 2],
  what: string
) {
  const query = { blob: blobOf(source.commit, source.paths[0]), from: 10, to: 12 };
  const recheck = await holdFakeGithub({ kind: "repository", repo: source.repo });
  await resetProxyRequests();
  const answered: { process: string; lines: readonly string[] | null }[] = [];
  const reads = (["a", "b"] as const).map((process, at) =>
    readSnippet(context, source.repo, query, { process, version: apis[at] }).then((read) => {
      answered.push({ lines: read.lines, process });
      return read;
    })
  );
  try {
    await expect
      .poll(
        async () => (await snippetUpstreams()).sort(),
        `${what}: the processes the reads reached`
      )
      .toEqual(["a", "b"]);
    await expect.poll(() => recheck.arrived(), `${what}: the recheck that reached GitHub`).toBe(1);
    expect(
      answered.filter(({ lines }) => lines !== null),
      `${what}: lines answered while the recheck is held`
    ).toEqual([]);
    // The other process waits for the held recheck rather than asking GitHub again.
    expect(await recheck.arrived(), `${what}: rechecks at GitHub while one is held`).toBe(1);
  } finally {
    await recheck.release();
    await Promise.allSettled(reads);
  }
  const [a, b] = await Promise.all(reads);
  if (a === undefined || b === undefined) throw new Error("two processes answer two reads");
  const both = [
    ["A", a, apis[0]],
    ["B", b, apis[1]],
  ] as const;
  for (const [name, read, api] of both)
    expect(read.status, `${what}: the snippet route on Dispatch ${name}, /api/v${api}`).toBe(200);
  expect(
    both.flatMap(([name, read]) =>
      read.lines !== null && (read.validityMs ?? 0) <= hours(23)
        ? [{ process: name, validityMs: read.validityMs }]
        : []
    ),
    `${what}: lines answered on the expired decision rather than the rechecked one`
  ).toEqual([]);
  return [a, b] as const;
}

/** Whether `page`'s current document draws a snippet of `href` at any moment from now on: one
 *  drawn now counts, and so does one drawn and withdrawn again before the reader is asked. Unlike
 *  `watchDrawnSnippets`, it starts in a document that drew `href` before, so a later draw counts.
 *  Answers a reader that also stops the observer. */
async function watchDrawsOf(page: Page, href: string): Promise<() => Promise<boolean>> {
  await page.evaluate((wanted) => {
    // The helper's own slot on the page's global object, which the reader below reads back.
    const slot = window as unknown as { __drawsOf?: { drawn: boolean; stop: () => void } };
    slot.__drawsOf?.stop();
    const seen = { drawn: false, stop: () => {} };
    const look = () => {
      for (const figure of document.querySelectorAll("figure[data-github-snippet]")) {
        if (figure.querySelector("figcaption a")?.getAttribute("href") === wanted)
          seen.drawn = true;
      }
    };
    look();
    const observer = new MutationObserver(look);
    observer.observe(document, { childList: true, subtree: true });
    seen.stop = () => observer.disconnect();
    slot.__drawsOf = seen;
  }, href);
  return () =>
    page.evaluate(() => {
      const slot = window as unknown as { __drawsOf?: { drawn: boolean; stop: () => void } };
      slot.__drawsOf?.stop();
      return slot.__drawsOf?.drawn === true;
    });
}

test("expired authority shares one recheck across replicas", async ({ page }) => {
  const [source] = await seedSources([{ label: "recheck", visibility: "PUBLIC" }]);
  if (source === undefined) throw new Error("one source seeded");
  await projectNaming(source.repo, "alice");
  await expectBoth(page.context(), source, 1, "lines", "the warm read");
  await ageGithubState({
    ageMs: hours(24) + minutes(1),
    kind: "visibility",
    repository: source.repo,
  });

  const counter = await previewCounter(source.repo);
  const [a, b] = await readsAcrossHeldRecheck(
    page.context(),
    source,
    [1, 2],
    "the expired decision"
  );
  expect([a.lines, b.lines], "both processes after the shared recheck").toEqual([
    tenToTwelve,
    tenToTwelve,
  ]);
  const rechecks = await counter.reads();
  expect(
    rechecks.length,
    `GitHub requests of the expired authority: ${JSON.stringify(rechecks)}`
  ).toBe(1);
  await expectBoth(page.context(), source, 2, "lines", "both processes after the recheck");
  expect(await counter.reads(), "GitHub requests once the recheck is shared").toEqual(rechecks);
});

// SLOW(>=2s): holds one process's claimed read, ends its lease, restarts that process.
test("a dead read claimant cannot publish after replacement", async ({ page }) => {
  const [source] = await seedSources([{ label: "claim", visibility: "PUBLIC" }]);
  if (source === undefined) throw new Error("one source seeded");
  await projectNaming(source.repo, "alice");
  const counter = await previewCounter(source.repo);
  const query = { blob: blobOf("main", source.paths[0]), from: 10, to: 12 };
  const claimed = await holdFakeGithub({ kind: "repository", limit: 1, repo: source.repo });
  try {
    const held = readSnippet(page.context(), source.repo, query, { process: "a" });
    await expect.poll(() => claimed.arrived(), "Dispatch A's claimed read at GitHub").toBe(1);
    // A stops renewing its claim, and main moves on at GitHub while A's answer is out.
    await ageGithubState({ kind: "read_claim", repository: source.repo });
    const moved = { ".dispatch/architecture/moved.md": "main moved on" };
    await patchFakeGithubRepo(source.repo, { files: moved });
    const head = branchHeadOf(moved);

    const replaced = await readSnippet(page.context(), source.repo, query, {
      process: "b",
      version: 2,
    });
    expect(replaced.status, "Dispatch B's read after the replacement").toBe(200);
    expect(replaced.commit, "the commit main names once B replaced the claim").toBe(head);
    expect(replaced.lines).toEqual(tenToTwelve);

    await claimed.release();
    expect((await held).status, "Dispatch A's answer to its own late read").toBe(200);
    const [a, b] = await readThroughBoth(page.context(), source.repo, query, 1);
    expect(
      [a.commit, b.commit],
      "the commit main names on both processes after A's late answer"
    ).toEqual([head, head]);

    await stopProcess("a");
    await startProcess("a");
    const [restartedA, stillB] = await readThroughBoth(page.context(), source.repo, query, 2);
    expect([restartedA.commit, stillB.commit], "the shared record after A restarted").toEqual([
      head,
      head,
    ]);
    expect(
      (await counter.reads()).length,
      "GitHub requests: A's claimed one and B's replacement"
    ).toBe(2);
  } finally {
    await claimed.release();
    await restoreProcesses();
  }
});

/** Two reads through both processes `apart` ms apart: each answer's remaining validity, which a
 *  server hit must count down rather than renew. */
async function validityAcrossHits(
  context: BrowserContext,
  source: Source,
  version: 1 | 2,
  apart: number
) {
  const query = { blob: blobOf(source.commit, source.paths[0]), from: 10, to: 12 };
  const first = await readThroughBoth(context, source.repo, query, version);
  // The second read comes `apart` ms after the first, so a hit that counts the remaining validity
  // down answers that much less, and a hit that renewed it would answer the same or more.
  await sleep(apart);
  const second = await readThroughBoth(context, source.repo, query, version);
  return {
    first: first.map((read) => read.validityMs ?? -1),
    second: second.map((read) => read.validityMs ?? -1),
  };
}

// SLOW(>=2s): ages four PUBLIC decisions to each side of their twenty-four hours.
test("visibility expires at twenty-four hours with and without event coverage", async ({
  page,
}) => {
  const sources = await seedSources(
    versions.flatMap((version) => [
      {
        installationEvents: ["repository"],
        label: `covered-v${version}`,
        visibility: "PUBLIC" as const,
      },
      { installationEvents: [], label: `uncovered-v${version}`, visibility: "PUBLIC" as const },
    ])
  );
  const cases = sources.map((source, index) => ({
    coverage: index % 2 === 0 ? "covered" : "uncovered",
    source,
    version: versions[Math.floor(index / 2)] ?? 1,
  }));
  for (const { source } of cases) await projectNaming(source.repo, "alice");
  for (const { coverage, source, version } of cases) {
    await expectBoth(page.context(), source, version, "lines", `the warm ${coverage} read`);
    // GitHub makes the repository private and no event arrives.
    await patchFakeGithubRepo(source.repo, { visibility: "PRIVATE" });
    await ageGithubState({
      ageMs: hours(24) - minutes(1),
      kind: "visibility",
      repository: source.repo,
    });
    const decided = await githubAuthority({ kind: "visibility", repository: source.repo });
    const before = await previewCounter(source.repo);
    // Two hits a second and a half apart: each counts the minute down, and neither renews the
    // decision's time; nothing ages the state between them, so a renewal would show.
    const hits = await validityAcrossHits(page.context(), source, version, 1_500);
    for (const validity of [...hits.first, ...hits.second]) {
      expect(
        validity,
        `the remaining validity of the ${coverage} decision a minute before its bound`
      ).toBeGreaterThan(0);
      expect(validity).toBeLessThanOrEqual(minutes(1));
    }
    expect(Math.max(...hits.second), "validity after a second hit, which counts down").toBeLessThan(
      Math.min(...hits.first)
    );
    expect(
      await githubAuthority({ kind: "visibility", repository: source.repo }),
      "the decision's time after two hits"
    ).toBe(decided);
    expect(
      await before.reads(),
      `GitHub requests of the ${coverage} decision before its bound`
    ).toEqual([]);

    await ageGithubState({
      ageMs: hours(24) + minutes(1),
      kind: "visibility",
      repository: source.repo,
    });
    const after = await previewCounter(source.repo);
    // Alice links no GitHub account: once GitHub says PRIVATE she reads nothing, and while that
    // answer's recheck is held neither process serves her the expired PUBLIC decision's lines.
    const what = `the ${coverage} decision a minute past its bound`;
    const [a, b] = await readsAcrossHeldRecheck(page.context(), source, [version, version], what);
    expect([a.lines, b.lines], `${what}, /api/v${version}`).toEqual([null, null]);
    expect(
      (await after.reads()).map(({ token }) => token),
      `the one shared recheck of the expired ${coverage} decision`
    ).toEqual(["installation"]);
  }
});

// SLOW(>=2s): ages two private proofs past their hour and two tokens past their expiry, one per version.
test("private proof expires at one hour or earlier token expiry", async ({ page }) => {
  const alice = githubUsers.alice;
  const sources = await seedSources([
    { label: "proof-v1", visibility: "PRIVATE" },
    { label: "proof-v2", visibility: "PRIVATE" },
    { label: "token-v1", visibility: "PRIVATE" },
    { label: "token-v2", visibility: "PRIVATE" },
  ]);
  const [proofV1, proofV2, tokenV1, tokenV2] = sources;
  if (
    proofV1 === undefined ||
    proofV2 === undefined ||
    tokenV1 === undefined ||
    tokenV2 === undefined
  ) {
    throw new Error("four sources");
  }
  for (const source of sources) await projectNaming(source.repo, "alice");
  let readable = sources.map((source) => source.repo);
  await seedGithubLinking([withReads(alice, readable)]);
  await linkThroughSettings(page, alice);

  for (const [source, version] of [
    [proofV1, 1],
    [proofV2, 2],
  ] as const) {
    await expectBoth(page.context(), source, version, "lines", "Alice's warm proof");
    // GitHub removes Alice from the repository and no membership event arrives: the map
    // replaces her reads, so the repository is gone from them.
    readable = readable.filter((repo) => repo !== source.repo);
    await changeFakeGithubUser(alice.login, withReads(alice, readable));
    await ageGithubState({
      ageMs: minutes(59),
      githubUserId: alice.id,
      kind: "proof",
      repository: source.repo,
    });
    const proved = await githubAuthority({
      githubUserId: alice.id,
      kind: "proof",
      repository: source.repo,
    });
    const before = await previewCounter(source.repo);
    const hits = await validityAcrossHits(page.context(), source, version, 1_500);
    expect(
      Math.max(...hits.second),
      "the proof's validity after a second hit, which counts down"
    ).toBeLessThan(Math.min(...hits.first));
    for (const validity of [...hits.first, ...hits.second])
      expect(validity).toBeLessThanOrEqual(minutes(1));
    expect(
      await githubAuthority({ githubUserId: alice.id, kind: "proof", repository: source.repo }),
      "the proof's time after two hits"
    ).toBe(proved);
    expect(await before.reads(), "GitHub requests of the proof before its hour").toEqual([]);
    await ageGithubState({
      ageMs: minutes(61),
      githubUserId: alice.id,
      kind: "proof",
      repository: source.repo,
    });
    const after = await previewCounter(source.repo);
    await expectBoth(page.context(), source, version, "none", "the proof a minute past its hour");
    expect(
      (await after.reads()).map(({ token, outcome }) => ({ outcome, token })),
      "the one recheck of Alice's expired proof, which GitHub refused"
    ).toEqual([{ outcome: "not_visible", token: `user:${alice.id}` }]);
  }

  // A ten-minute-old proof made with a token that has since expired, at GitHub and in Dispatch,
  // whose refresh GitHub refuses so a new token cannot mask the expiry: once per version, each on
  // a connection of its own, so the second version reads a connection the first never ended.
  for (const [source, version] of [
    [tokenV1, 1],
    [tokenV2, 2],
  ] as const) {
    await test.step(`token expiry through /api/v${version}`, async () => {
      if (version === 2) {
        await changeFakeGithubUser(alice.login, { refresh: "rotate" });
        await linkThroughSettings(page, alice, { action: "Reconnect GitHub" });
      }
      expect(
        (await githubAccount(page.context())).state,
        "the connection the expiry starts from"
      ).toBe("connected");
      await expectBoth(
        page.context(),
        source,
        version,
        "lines",
        "Alice's warm proof of the token's repository"
      );
      await changeFakeGithubUser(alice.login, { refresh: "invalid" });
      await ageGithubState({
        ageMs: minutes(10),
        githubUserId: alice.id,
        kind: "proof",
        repository: source.repo,
      });
      expect(
        await expireFakeGithubAccessTokens(alice.login),
        "tokens GitHub expired"
      ).toBeGreaterThan(0);
      await ageGithubState({ expiresInMs: -minutes(1), githubUserId: alice.id, kind: "token" });
      const refreshesBefore = (await fakeGithubOAuth()).refreshes.length;
      const sinceExpiry = await previewCounter(source.repo);
      await expectBoth(
        page.context(),
        source,
        version,
        "none",
        "a valid-aged proof past its token's expiry"
      );
      expect(
        (await sinceExpiry.reads()).filter((read) => read.token === `user:${alice.id}`),
        "GitHub requests made with the expired token"
      ).toEqual([]);
      const refreshes = (await fakeGithubOAuth()).refreshes.slice(refreshesBefore);
      expect(
        refreshes.map(({ outcome }) => outcome),
        "the refused refresh, as GitHub recorded it"
      ).toEqual(["bad_refresh_token"]);
      const status = await githubAccount(page.context());
      expect(status.state).toBe("reconnect_required");
    });
  }
});

// SLOW(>=2s): reads aged decisions and proofs, then draws each version's 23-hour-old decision on a page clock.
test("browser gets only remaining lifetime", async ({ page }) => {
  const alice = githubUsers.alice;
  const sources = await seedSources([
    { label: "remaining-v1", visibility: "PUBLIC" },
    { label: "remaining-v2", visibility: "PUBLIC" },
    { label: "remaining-private", visibility: "PRIVATE" },
    { label: "remaining-page-v1", visibility: "PUBLIC" },
    { label: "remaining-page-v2", visibility: "PUBLIC" },
  ]);
  const [publicV1, publicV2, privateSource, pageV1, pageV2] = sources;
  if (
    publicV1 === undefined ||
    publicV2 === undefined ||
    privateSource === undefined ||
    pageV1 === undefined ||
    pageV2 === undefined
  ) {
    throw new Error("five sources");
  }
  const projects: string[] = [];
  for (const source of sources) projects.push(await projectNaming(source.repo, "alice"));

  for (const [source, version] of [
    [publicV1, 1],
    [publicV2, 2],
  ] as const) {
    await expectBoth(page.context(), source, version, "lines", "the warm decision");
    await ageGithubState({ ageMs: hours(23), kind: "visibility", repository: source.repo });
    for (const read of await readThroughBoth(
      page.context(),
      source.repo,
      { blob: blobOf(source.commit, source.paths[0]), from: 10, to: 12 },
      version
    )) {
      expect(read.cacheControl, `/api/v${version} Cache-Control`).toBe("private, no-store");
      expect(read.repositoryId, `/api/v${version} repository id`).toBe(String(source.databaseId));
      expect(read.validityMs, `/api/v${version} validity of a 23-hour-old decision`).not.toBeNull();
      expect(read.validityMs ?? 0).toBeLessThanOrEqual(hours(1));
      expect(read.validityMs ?? 0).toBeGreaterThan(hours(1) - minutes(2));
    }
  }

  await seedGithubLinking([withReads(alice, [privateSource.repo])]);
  await linkThroughSettings(page, alice);
  await expectBoth(page.context(), privateSource, 1, "lines", "Alice's warm proof");
  await ageGithubState({
    ageMs: minutes(50),
    githubUserId: alice.id,
    kind: "proof",
    repository: privateSource.repo,
  });
  const privateQuery = {
    blob: blobOf(privateSource.commit, privateSource.paths[0]),
    from: 10,
    to: 12,
  };
  for (const read of await readThroughBoth(page.context(), privateSource.repo, privateQuery, 2)) {
    expect(read.validityMs ?? hours(2), "validity of a 50-minute-old proof").toBeLessThanOrEqual(
      minutes(10)
    );
    expect(read.validityMs ?? 0).toBeGreaterThan(minutes(8));
  }
  await ageGithubState({ expiresInMs: minutes(5), githubUserId: alice.id, kind: "token" });
  for (const read of await readThroughBoth(page.context(), privateSource.repo, privateQuery, 1)) {
    expect(
      read.validityMs ?? hours(2),
      "validity under a token expiring in five minutes"
    ).toBeLessThanOrEqual(minutes(5));
    expect(read.validityMs ?? 0).toBeGreaterThan(minutes(3));
  }

  await watchSnippetAnswers(page.context());
  await page.clock.install();
  for (const [index, source] of [pageV1, pageV2].entries()) {
    const version = versions[index];
    if (version === undefined) throw new Error("one version per page source");
    await test.step(`the page's remaining lifetime through /api/v${version}`, async () => {
      await expectBoth(page.context(), source, version, "lines", "the page source's warm decision");
      await ageGithubState({ ageMs: hours(23), kind: "visibility", repository: source.repo });
      await readThrough(page, source.repo, version);
      await resetProxyRequests();
      const asked = snippetRequests(page, source.repo);
      const href = linkOf(source);
      const figure = `figure[data-github-snippet] figcaption a[href="${href}"]`;
      const drawn = await drawLinks(page, projects[3 + index] ?? "", [href]);
      expect(asked.length, "the page's first read").toBe(1);
      await page.clock.fastForward(minutes(58));
      await expect((await redrawComment(page, drawn)).locator(figure)).toHaveCount(1);
      expect(asked.length, "reads of a kept answer inside its remaining hour").toBe(1);
      await page.clock.fastForward(minutes(3));
      // The read the redraw starts once the remaining hour has passed is held before it reaches
      // Dispatch, and the card is looked at while it is held: a page that drew the expired answer
      // as it asked again would show it here.
      const gate = Promise.withResolvers<void>();
      let held = 0;
      const sourceRoute = (url: URL) =>
        url.pathname.endsWith(`/repositories/${source.repo}/snippet`);
      const hold = async (route: Route) => {
        held += 1;
        await gate.promise;
        await route.fallback();
      };
      await page.route(sourceRoute, hold);
      const card = await redrawComment(page, drawn);
      const drawnWhileHeld = await watchDrawsOf(page, href);
      try {
        await expect
          .poll(() => asked.length, `reads once the remaining hour has passed, /api/v${version}`)
          .toBe(2);
        await expect
          .poll(() => held, "the page's read held once the remaining hour has passed")
          .toBe(1);
        await expect(card.locator("figure[data-github-snippet]")).toHaveCount(0);
        await expect(card.locator(`a[href="${href}"]`)).toBeVisible();
        expect(await drawnWhileHeld(), "a snippet of the link drawn while its read is held").toBe(
          false
        );
      } finally {
        gate.resolve();
      }
      await snippetAnswersHandled(page);
      await page.unroute(sourceRoute, hold);
      await expect(card.locator(figure)).toHaveCount(1);
      await expectForwardedThrough(source.repo, version, asked.length);
    });
  }
});

/** Fetches the page's snippet read `route` holds through `version`: the page's client asks only
 *  /api/v1, so for version 2 the route sends the read's own query to /api/v2, and the page's own
 *  decision is made on the version-2 answer. */
function answerThrough(route: Route, version: 1 | 2) {
  const url = new URL(route.request().url());
  if (version === 2) url.pathname = url.pathname.replace(/^\/api\/v1\//, "/api/v2/");
  return route.fetch({ url: url.href });
}

/** Sends every read the page makes of `repo` from now on through `version`, beneath any route a
 *  step then adds for it: nothing for version 1, which is the version the page asks. */
async function readThrough(page: Page, repo: string, version: 1 | 2): Promise<void> {
  if (version === 2) {
    await page.route(
      (url) => url.pathname.endsWith(`/repositories/${repo}/snippet`),
      async (route) => route.fulfill({ response: await answerThrough(route, version) })
    );
  }
}

/** The API version, `v1` or `v2`, of each snippet read of `repo` the round-robin proxy forwarded
 *  to Dispatch (`GET /_proxy/requests`, e2e/round-robin-proxy.ts). */
async function forwardedVersions(repo: string): Promise<string[]> {
  const response = await fetch(`${dispatchOrigin()}/_proxy/requests`);
  expect(response.status, "GET /_proxy/requests").toBe(200);
  const forwarded = (await response.json()) as { path: string }[];
  return forwarded.flatMap(({ path }) => {
    const read = /^\/api\/(v[12])\/repositories\/([^?]+)\/snippet\?/.exec(path);
    return read !== null && read[2] === repo ? [read[1] ?? ""] : [];
  });
}

/** Waits until the proxy forwarded at least `count` reads of `repo`, then expects each read it
 *  forwarded to have reached Dispatch through `/api/v${version}`. */
async function expectForwardedThrough(repo: string, version: 1 | 2, count: number): Promise<void> {
  await expect
    .poll(
      async () => (await forwardedVersions(repo)).length,
      `the reads of ${repo} the proxy forwarded`
    )
    .toBeGreaterThanOrEqual(count);
  const forwarded = await forwardedVersions(repo);
  expect(forwarded, `the API version each read of ${repo} reached Dispatch through`).toEqual(
    forwarded.map(() => `v${version}`)
  );
}

// SLOW(>=2s): strips and delays answers in the page, and changes the link under a retained and a held answer, through each API version.
test("late or metadata-free answers give no reusable grant", async ({ page }) => {
  const alice = githubUsers.alice;
  const sources = await seedSources(
    versions.flatMap((version) => [
      { label: `no-metadata-v${version}`, visibility: "PUBLIC" as const },
      { label: `late-v${version}`, visibility: "PUBLIC" as const },
      { label: `retained-v${version}`, visibility: "PRIVATE" as const },
      { label: `in-flight-v${version}`, visibility: "PRIVATE" as const },
    ])
  );
  const projects: string[] = [];
  for (const source of sources) projects.push(await projectNaming(source.repo, "alice"));
  // Each version's own four sources, with the projects naming them: the first version's first.
  const cases = versions.map((version, at) => {
    const [bare, late, retained, inFlight] = sources.slice(4 * at, 4 * at + 4);
    if (
      bare === undefined ||
      late === undefined ||
      retained === undefined ||
      inFlight === undefined
    ) {
      throw new Error("four sources a version");
    }
    return {
      bare,
      inFlight,
      late,
      projects: projects.slice(4 * at, 4 * at + 4),
      retained,
      version,
    };
  });
  const drawnSnippets = await watchDrawnSnippets(page);
  await watchSnippetAnswers(page.context());

  for (const { bare, projects: own, version } of cases) {
    await test.step(`an answer with no validity through /api/v${version}`, async () => {
      await readThrough(page, bare.repo, version);
      await page.route(
        (url) => url.pathname.endsWith(`/repositories/${bare.repo}/snippet`),
        async (route) => {
          const response = await answerThrough(route, version);
          const headers = Object.fromEntries(
            Object.entries(response.headers()).filter(
              ([name]) => name !== "x-dispatch-snippet-validity-ms"
            )
          );
          await route.fulfill({ body: await response.body(), headers, status: response.status() });
        }
      );
      const asked = snippetRequests(page, bare.repo);
      const answered = page.waitForResponse((response) =>
        response.url().includes(`/repositories/${bare.repo}/snippet`)
      );
      const drawn = await drawLinks(page, own[0] ?? "", [linkOf(bare)], "unchecked");
      await answered;
      // Until the page has handled the answer its read is still out, and a redraw would join it.
      await snippetAnswersHandled(page);
      expect(asked.length, "the page's read of the bare answer").toBe(1);
      await redrawComment(page, drawn);
      await expect
        .poll(() => asked.length, "reads after a draw of an answer with no validity")
        .toBe(2);
      await expectForwardedThrough(bare.repo, version, asked.length);
    });
  }

  for (const { late, projects: own, version } of cases) {
    await test.step(`an answer whose remaining authority ran out on its way through /api/v${version}`, async () => {
      await expectBoth(page.context(), late, version, "lines", "the late source's warm decision");
      // The page is prepared first (its issue, its comment, its route); the decision is aged as the
      // page's own request is intercepted, so the interval the server answers is measured from that
      // moment, and the answer is held past that interval before the page receives it.
      let interval: number | null = null;
      const lateRoute = (url: URL) => url.pathname.endsWith(`/repositories/${late.repo}/snippet`);
      await readThrough(page, late.repo, version);
      await page.route(lateRoute, async (route) => {
        await ageGithubState({
          ageMs: hours(24) - seconds(2),
          kind: "visibility",
          repository: late.repo,
        });
        const response = await answerThrough(route, version);
        const validity = response.headers()["x-dispatch-snippet-validity-ms"] ?? "";
        interval = /^\d+$/.test(validity) ? Number(validity) : null;
        // Hold the answer 1.5 s past the interval it carries, beyond any transit or timer skew, so
        // the page receives an answer whose remaining authority already ran out on its way.
        await sleep((interval ?? 0) + 1_500);
        await route.fulfill({ response });
      });
      const asked = snippetRequests(page, late.repo);
      const answered = page.waitForResponse((response) =>
        response.url().includes(`/repositories/${late.repo}/snippet`)
      );
      const href = linkOf(late);
      const drawn = await drawLinks(page, own[1] ?? "", [href], "unchecked");
      await answered;
      expect(interval, "the remaining interval the server answered").not.toBeNull();
      expect(interval ?? 0).toBeGreaterThan(0);
      expect(interval ?? 0).toBeLessThanOrEqual(seconds(2));
      // The answer arrived past its interval: once the page has handled it, the first draw keeps
      // the link plain, with no source, and the observer saw no figure of it at any moment.
      await snippetAnswersHandled(page);
      await expect(drawn.scope.locator(`a[href="${href}"]`)).toBeVisible();
      await expect(drawn.scope.locator("figure[data-github-snippet]")).toHaveCount(0);
      expect(await drawnSnippets(), "snippets the page drew at any moment").not.toContain(href);
      expect(asked.length, "the page's read of the late answer").toBe(1);
      await page.unroute(lateRoute);
      await redrawComment(page, drawn);
      await expect
        .poll(() => asked.length, "reads after a draw of an answer that arrived expired")
        .toBe(2);
      // The page's reads, after the two warm reads both processes answered.
      await expectForwardedThrough(late.repo, version, asked.length + 2);
    });
  }

  for (const { inFlight, projects: own, retained, version } of cases) {
    await test.step(`a link change under a retained and an in-flight answer through /api/v${version}`, async () => {
      if (version === 1) {
        await seedGithubLinking([withReads(alice, [retained.repo, inFlight.repo])]);
        await linkThroughSettings(page, alice);
      } else {
        // The first version's step left Alice linked and GitHub denying her: GitHub permits her
        // this version's two sources again, and the change below is this version's own.
        await changeFakeGithubUser(alice.login, withReads(alice, [retained.repo, inFlight.repo]));
      }
      await readThrough(page, retained.repo, version);
      await readThrough(page, inFlight.repo, version);
      const retainedReads = snippetRequests(page, retained.repo);
      const inFlightReads = snippetRequests(page, inFlight.repo);
      // The in-flight read is answered by the server at once, under the link it started with, and
      // its answer is held in the page's network until the link has changed: what the page then
      // does with it is the browser's own decision.
      const fetched = Promise.withResolvers<unknown>();
      const gate = Promise.withResolvers<void>();
      const inFlightRoute = (url: URL) =>
        url.pathname.endsWith(`/repositories/${inFlight.repo}/snippet`);
      await page.route(inFlightRoute, async (route) => {
        const response = await answerThrough(route, version);
        fetched.resolve(await response.json());
        await gate.promise;
        await route.fulfill({ response });
      });
      const retainedHref = linkOf(retained);
      const inFlightHref = linkOf(inFlight);
      const drawn = await drawLinks(page, own[2] ?? "", [retainedHref, inFlightHref], 1);
      await expect(
        drawn.scope.locator(`figure[data-github-snippet] figcaption a[href="${retainedHref}"]`)
      ).toHaveCount(1);
      expect(await fetched.promise, "the in-flight answer, made under the old link").toEqual({
        snippet: expect.objectContaining({ lines: tenToTwelve }),
      });

      // Another page of the same browser unlinks and links again, and GitHub then denies Alice:
      // the first page keeps its module state, its retained answer and its held request.
      const before = await githubAccount(page.context());
      const other = await page.context().newPage();
      try {
        await other.goto(`${dispatchOrigin()}/settings`);
        await githubAction(other, "Disconnect GitHub").click();
        await expect(githubAction(other, "Connect GitHub")).toBeVisible();
        await linkThroughSettings(other, alice);
      } finally {
        await other.close();
      }
      const after = await githubAccount(page.context());
      expect(
        BigInt(after.connection_generation),
        "the link generation after the change"
      ).toBeGreaterThan(BigInt(before.connection_generation));
      await changeFakeGithubUser(alice.login, withReads(alice, []));
      // While the in-flight answer is still held, this page has taken the change in: the retained
      // answer's figure is withdrawn, so the held answer is let through after the change.
      await expect(drawn.scope.locator("figure[data-github-snippet]")).toHaveCount(0);
      const delivered = page.waitForResponse((response) =>
        response.url().includes(`/repositories/${inFlight.repo}/snippet`)
      );
      gate.resolve();
      await delivered;
      // The route holds only the read it gated: the reads the navigations below start go to the
      // server, and none is left in a handler when the test ends.
      await page.unroute(inFlightRoute);
      await snippetAnswersHandled(page);
      // Neither the answer the page retained nor the one that arrived after the change draws, and
      // the observer saw no figure of the held answer at any moment, not even one withdrawn again.
      expect(await drawnSnippets(), "snippets the page drew at any moment").not.toContain(
        inFlightHref
      );
      await expect(drawn.scope.locator("figure[data-github-snippet]")).toHaveCount(0);
      for (const href of [retainedHref, inFlightHref])
        await expect(drawn.scope.locator(`a[href="${href}"]`)).toBeVisible();
      const asked = snippetRequests(page, retained.repo);
      const card = await redrawComment(page, drawn);
      await expect
        .poll(() => asked.length, "reads of the retained link after the change")
        .toBeGreaterThan(0);
      await snippetAnswersHandled(page);
      await expect(card.locator("figure[data-github-snippet]")).toHaveCount(0);
      await expectForwardedThrough(retained.repo, version, retainedReads.length);
      await expectForwardedThrough(inFlight.repo, version, inFlightReads.length);
    });
  }
});

// SLOW(>=2s): ages null and denied answers to each side of their minute.
test("denied and null answers recover after one minute", async ({ page }) => {
  const alice = githubUsers.alice;
  const sources = await seedSources([
    { label: "null-v1", visibility: "null" },
    { label: "null-v2", visibility: "null" },
    { label: "denied-v1", visibility: "PRIVATE" },
    { label: "denied-v2", visibility: "PRIVATE" },
  ]);
  const [nullV1, nullV2, deniedV1, deniedV2] = sources;
  if (
    nullV1 === undefined ||
    nullV2 === undefined ||
    deniedV1 === undefined ||
    deniedV2 === undefined
  ) {
    throw new Error("four sources");
  }
  for (const source of sources) await projectNaming(source.repo, "alice");
  // Alice's GitHub user reads both null sources, so GitHub's answer to her token names each
  // repository with its null visibility, a denial of the repository itself; it denies her token
  // each PRIVATE source until the loop grants it, a denial of her alone.
  let readable = [nullV1.repo, nullV2.repo];
  await seedGithubLinking([withReads(alice, readable)]);
  await linkThroughSettings(page, alice);

  for (const [source, version, kind] of [
    [nullV1, 1, "null"],
    [nullV2, 2, "null"],
    [deniedV1, 1, "denied"],
    [deniedV2, 2, "denied"],
  ] as const) {
    await expectBoth(page.context(), source, version, "none", `the ${kind} answer`);
    const cached = await previewCounter(source.repo);
    await expectBoth(page.context(), source, version, "none", `the ${kind} answer read again`);
    expect(await cached.reads(), `GitHub requests of a fresh ${kind} answer`).toEqual([]);
    // GitHub now grants what it refused.
    if (kind === "null") {
      await patchFakeGithubRepo(source.repo, { visibility: "PUBLIC" });
    } else {
      readable = [...readable, source.repo];
      await changeFakeGithubUser(alice.login, withReads(alice, readable));
    }
    const denial = { ageMs: seconds(59), kind: "denial" as const, repository: source.repo };
    await ageGithubState(kind === "null" ? denial : { ...denial, githubUserId: alice.id });
    const before = await previewCounter(source.repo);
    await expectBoth(
      page.context(),
      source,
      version,
      "none",
      `the ${kind} answer a second before its minute`
    );
    expect(await before.reads(), `GitHub requests of the ${kind} answer before its minute`).toEqual(
      []
    );
    await ageGithubState(
      kind === "null"
        ? { ...denial, ageMs: seconds(61) }
        : { ...denial, ageMs: seconds(61), githubUserId: alice.id }
    );
    const after = await previewCounter(source.repo);
    await expectBoth(
      page.context(),
      source,
      version,
      "lines",
      `the ${kind} answer a second past its minute`
    );
    expect((await after.reads()).length, `the recheck of the ${kind} answer`).toBeGreaterThan(0);
  }
});

/** The numeric user's bucket the fake GitHub keeps for `user`, which must exist. */
async function bucketOf(user: { readonly id: number }) {
  const bucket = (await fakeGithubOAuth()).buckets[String(user.id)];
  expect(bucket, `the fake GitHub's buckets of user ${user.id}`).toBeDefined();
  expect(bucket?.user_id, "the bucket's numeric user").toBe(user.id);
  return bucket as NonNullable<typeof bucket>;
}

/** Both processes' answers to one snippet read, `[A's, B's]` (`bothLines`). */
type BothAnswers = readonly [readonly string[] | null, readonly string[] | null];

/** `expectBoth`, answering what both processes returned, for a step's receipt. */
async function expectBothAnswers(
  context: BrowserContext,
  source: Source,
  version: 1 | 2,
  want: "lines" | "none",
  what: string
): Promise<BothAnswers> {
  const wanted = want === "lines" ? tenToTwelve : null;
  const answers = await bothLines(context, source, version);
  expect(answers, `${what}, /api/v${version}`).toEqual([wanted, wanted]);
  return answers;
}

/** Every scope `github_rate_limits` records, once no row of it holds a token the fake GitHub
 *  issued, in any of its `tokenForms`: a scope names a numeric user or an installation, never a
 *  bearer. The caller's check of which scopes exist comes after this scan, so a scope that carries
 *  a bearer fails here rather than as a scope that is missing. */
async function expectRateScopesClean(what: string): Promise<string[]> {
  const tokens = await issuedGithubTokens();
  expect(tokens.length, `${what}: the tokens the fake GitHub issued`).toBeGreaterThan(0);
  const forms = tokens.flatMap(tokenForms);
  const rows = (
    await sql("select scope || E'\\t' || r::text from github_rate_limits r order by scope")
  )
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => {
      const tab = line.indexOf("\t");
      return { row: line.slice(tab + 1), scope: line.slice(0, tab) };
    });
  expect(rows.length, `${what}: the rows of github_rate_limits`).toBeGreaterThan(0);
  expect(
    rows
      .filter(({ row }) => forms.some((form) => row.includes(form)))
      .map(({ scope }) =>
        forms.reduce((shown, form) => shown.replaceAll(form, "<issued token>"), scope)
      ),
    `${what}: rate scopes holding a token the fake GitHub issued`
  ).toEqual([]);
  return rows.map(({ scope }) => scope);
}

/** A Dispatch process's shared LISTEN connection (`dispatch-listener <process id>`,
 *  packages/envoy/internal/dispatch/docs/room_sync.go), its backend, and whether its LISTEN stands:
 *  the connection is named before it listens (store.Pool.Dedicated), so a named backend whose last
 *  statement is neither the LISTEN nor the idle ping after it (pglisten.Listener) hears nothing yet. */
interface ListenerBackend {
  readonly name: string;
  readonly pid: number;
  readonly listening: boolean;
}

/** Each process's shared LISTEN connection connected now, oldest first. */
async function listenerBackends(): Promise<ListenerBackend[]> {
  const rows = await sql(
    "select application_name || E'\\t' || pid || E'\\t' || " +
      "case when query like 'listen %' or query = '-- ping' then 'listening' else 'named' end " +
      "from pg_stat_activity " +
      "where datname = current_database() and application_name like 'dispatch-listener %' " +
      "order by backend_start, application_name"
  );
  return rows
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => {
      const [name = "", pid = "", state = ""] = line.split("\t");
      return { listening: state === "listening", name, pid: Number(pid) };
    });
}

/** Ends `target`'s shared LISTEN connection and holds its redial off until `reconnect`, while
 *  `connected`, the other process's, stays up. A process names its listener connection only once
 *  logged in (store.Pool.Dedicated), so the hold is an `on login` event trigger on each login that
 *  carries no `dispatch-` name yet: it waits on an advisory lock this worker's psql session holds.
 *  The trigger's own lock_timeout bounds a login the row never lets through. */
async function disconnectListener(
  target: ListenerBackend,
  connected: ListenerBackend
): Promise<{
  expectOutage(when: string): Promise<void>;
  reconnect(): Promise<void>;
  release(): Promise<void>;
}> {
  const gate = `e2e_listener_gate_${randomBytes(6).toString("hex")}`;
  const key = randomBytes(6).readUIntBE(0, 6);
  let locked = false;
  const release = async () => {
    if (locked) {
      locked = false;
      await sql(`select pg_advisory_unlock(${key})`);
    }
    await sql(`drop event trigger if exists ${gate}`, `drop function if exists ${gate}()`);
  };
  const expectOutage = async (when: string) => {
    const now = await listenerBackends();
    expect(
      now.filter((backend) => backend.name === target.name),
      `${target.name}'s listener connection ${when}`
    ).toEqual([]);
    expect(
      now.filter((backend) => backend.name === connected.name),
      `${connected.name}'s listener connection ${when}`
    ).toEqual([connected]);
  };
  try {
    await sql(`select pg_advisory_lock(${key})`);
    locked = true;
    await sql(
      `create function ${gate}() returns event_trigger language plpgsql as $$ begin ` +
        "if current_setting('application_name') not like 'dispatch-%' then " +
        "perform set_config('lock_timeout', '30s', true); " +
        `perform pg_advisory_lock_shared(${key}); perform pg_advisory_unlock_shared(${key}); ` +
        "end if; end $$",
      `create event trigger ${gate} on login execute function ${gate}()`
    );
    expect(
      await sql(`select pg_terminate_backend(${target.pid})`),
      `the end of ${target.name}'s backend ${target.pid}`
    ).toBe("t");
    await expect
      .poll(
        () =>
          sql(
            "select count(*) from pg_locks where locktype = 'advisory' and not granted " +
              `and classid = '${Math.floor(key / 2 ** 32)}'::oid ` +
              `and objid = '${key % 2 ** 32}'::oid and objsubid = 1`
          ),
        { message: `a redial held at the login gate once ${target.name} ended`, timeout: 15_000 }
      )
      .not.toBe("0");
    await expectOutage("while its redial is held");
  } catch (error) {
    await release();
    throw error;
  }
  return {
    expectOutage,
    reconnect: async () => {
      await release();
      await expect
        .poll(
          async () =>
            (await listenerBackends()).some(
              (backend) =>
                backend.name === target.name && backend.pid !== target.pid && backend.listening
            ),
          { message: `${target.name}'s LISTEN on a new backend`, timeout: 15_000 }
        )
        .toBe(true);
      expect(
        (await listenerBackends()).filter((backend) => backend.name === connected.name),
        `${connected.name}'s listener connection once ${target.name} reconnected`
      ).toEqual([connected]);
    },
    release,
  };
}

// SLOW(>=2s): empties one user's GraphQL and REST buckets, then reads fresh Bob and App sources beside each limit.
test("one GitHub user cannot exhaust another user or the App", async ({ page }) => {
  const alice = githubUsers.alice;
  const bob = githubUsers.bob;
  const sources = await seedSources([
    { label: "alice-private", visibility: "PRIVATE" },
    { label: "bob-private", visibility: "PRIVATE" },
    { label: "public", visibility: "PUBLIC" },
    { label: "bob-private-rest", visibility: "PRIVATE" },
    { label: "public-rest", visibility: "PUBLIC" },
  ]);
  const [aliceSource, bobSource, publicSource, bobRestSource, publicRestSource] = sources;
  if (
    aliceSource === undefined ||
    bobSource === undefined ||
    publicSource === undefined ||
    bobRestSource === undefined ||
    publicRestSource === undefined
  )
    throw new Error("five sources");
  for (const source of sources) await projectNaming(source.repo, "everyone");
  await seedGithubLinking([
    withReads(alice, [aliceSource.repo]),
    withReads(bob, [bobSource.repo, bobRestSource.repo]),
  ]);
  await linkThroughSettings(page, alice);
  const bobBrowser = await readerBrowser(page, verifiedPeople.bob, bob);
  try {
    await test.step("Alice's GraphQL bucket empty", async () => {
      await setFakeGithubRate({ graphql_remaining: 0, login: alice.login });
      const counter = await previewCounter(aliceSource.repo);
      const bobCounter = await previewCounter(bobSource.repo);
      const appCounter = await previewCounter(publicSource.repo);
      const before = await fakeGithubOAuth();
      const lines = await bothLines(page.context(), aliceSource, 1);
      const aliceArrivals = (await counter.reads()).filter((read) => read.user_id === alice.id);
      expect(aliceArrivals.length, "requests made for Alice's proof").toBeGreaterThan(0);
      // Lines stand on an answered request of Alice's own; a refused GraphQL request is no proof.
      const answered = aliceArrivals.some((read) => read.outcome === "answered");
      expect(
        lines,
        `Alice's lines beside her empty GraphQL bucket: ${JSON.stringify(aliceArrivals)}`
      ).toEqual(answered ? [tenToTwelve, tenToTwelve] : [null, null]);
      expect(
        aliceArrivals.filter(
          (read) => read.transport === "graphql" && read.outcome === "rate_limited"
        ).length,
        "Alice's GraphQL requests her empty bucket refused"
      ).toBeGreaterThan(0);
      expect(
        aliceArrivals
          .filter((read) => read.transport === "graphql")
          .every((read) => read.outcome === "rate_limited"),
        "Alice's GraphQL requests, each refused by her own empty bucket"
      ).toBe(true);
      expect(
        (await counter.reads()).filter(
          (read) => read.kind === "proof" && read.user_id !== alice.id
        ),
        "proofs of Alice's private source made with the App's or Bob's authority"
      ).toEqual([]);
      const bobLines: Record<string, BothAnswers> = {};
      const appLines: Record<string, BothAnswers> = {};
      for (const version of versions) {
        bobLines[`v${version}`] = await expectBothAnswers(
          bobBrowser,
          bobSource,
          version,
          "lines",
          "Bob beside Alice's empty GraphQL bucket"
        );
        appLines[`v${version}`] = await expectBothAnswers(
          page.context(),
          publicSource,
          version,
          "lines",
          "a PUBLIC source as the App reads it"
        );
      }
      const bobBucket = await bucketOf(bob);
      expect(bobBucket.graphql.refused + bobBucket.core.refused, "Bob's refused requests").toBe(0);
      const bobReads = await bobCounter.reads();
      const appReads = await appCounter.reads();
      expect(
        bobReads.filter(
          (read) =>
            read.kind === "file" &&
            read.transport === "graphql" &&
            read.token === `user:${bob.id}` &&
            read.outcome === "answered"
        ).length,
        "Bob's uncached GraphQL-step file reads that reached GitHub"
      ).toBeGreaterThan(0);
      expect(
        appReads.filter(
          (read) =>
            read.kind === "file" &&
            read.transport === "graphql" &&
            read.token === "installation" &&
            read.outcome === "answered"
        ).length,
        "the App's uncached GraphQL-step file reads that reached GitHub"
      ).toBeGreaterThan(0);
      const after = await fakeGithubOAuth();
      expect(bobBucket.graphql.used, "Bob's GraphQL-step GitHub cost receipt").toBeGreaterThan(
        before.buckets[String(bob.id)]?.graphql.used ?? 0
      );
      expect(
        Object.values(after.installation_buckets).reduce((sum, bucket) => sum + bucket.used, 0),
        "the App's GraphQL-step GitHub cost receipt"
      ).toBeGreaterThan(
        Object.values(before.installation_buckets).reduce((sum, bucket) => sum + bucket.used, 0)
      );
      for (const [installation, bucket] of Object.entries(after.installation_buckets)) {
        expect(bucket.refused, `refused requests of installation ${installation}`).toBe(0);
      }
      const scopes = await expectRateScopesClean("the GraphQL step");
      expect(scopes, "the GraphQL step's recorded rate scopes").toContain(
        `graphql:user:${alice.id}`
      );
      await test.info().attach("graphql-step-github-reads-costs-and-lines", {
        body: JSON.stringify({
          aliceArrivals,
          appReads,
          bobReads,
          costs: {
            aliceAfter: after.buckets[String(alice.id)],
            aliceBefore: before.buckets[String(alice.id)],
            appAfter: after.installation_buckets,
            appBefore: before.installation_buckets,
            bobAfter: after.buckets[String(bob.id)],
            bobBefore: before.buckets[String(bob.id)],
          },
          lines: { alice: lines, app: appLines, bob: bobLines },
          scopes,
        }),
        contentType: "application/json",
      });
    });

    await test.step("Alice's REST bucket empty", async () => {
      const restBefore = await fakeGithubOAuth();
      // GitHub's /user is a REST read Dispatch makes with the person's own token when it links an
      // account: the real consumer of Alice's REST bucket.
      await setFakeGithubRate({ core_remaining: 0, graphql_remaining: 5000, login: alice.login });
      // Age Alice's proof from the GraphQL step so her next read rechecks over REST while her
      // GraphQL limit is still held, exercising the shared REST limiter that OAuth's /user bypasses.
      await ageGithubState({
        ageMs: hours(2),
        githubUserId: alice.id,
        kind: "proof",
        repository: aliceSource.repo,
      });
      const aliceCounter = await previewCounter(aliceSource.repo);
      const aliceRestLines = await expectBothAnswers(
        page.context(),
        aliceSource,
        1,
        "none",
        "Alice beside her empty REST bucket"
      );
      expect(
        (await aliceCounter.reads())
          .filter((read) => read.transport === "rest" && read.user_id === alice.id)
          .map(({ outcome }) => outcome),
        "Alice's repository proof refused by her REST bucket"
      ).toContain("rate_limited");
      await page.goto(`${dispatchOrigin()}/settings`);
      await githubAction(page, "Disconnect GitHub").click();
      await expect(githubAction(page, "Connect GitHub")).toBeVisible();
      const identitiesBefore = (await fakeGithubOAuth()).identity_reads.length;
      await startLink(page, alice.login);
      const refused = await settleCallback(page, () =>
        page.getByRole("button", { exact: true, name: "Authorize" }).click()
      );
      expect(refused.stage, "the link reached its completion").toBe("completion");
      expect(
        refused.status,
        "the completion while GitHub refuses Alice's /user"
      ).toBeGreaterThanOrEqual(400);
      expect(refused.status, "the completion while GitHub refuses Alice's /user").not.toBe(500);
      const identities = (await fakeGithubOAuth()).identity_reads.slice(identitiesBefore);
      expect(
        identities.map(({ outcome, user_id }) => ({ outcome, user_id })),
        "the /user GitHub refused"
      ).toEqual([{ outcome: "rate_limited", user_id: alice.id }]);
      expect(
        (await githubAccount(page.context())).state,
        "Alice's account without a verified identity"
      ).toBe("unlinked");
      const bobCounter = await previewCounter(bobRestSource.repo);
      const appCounter = await previewCounter(publicRestSource.repo);
      const before = await fakeGithubOAuth();
      const bobRestLines: Record<string, BothAnswers> = {};
      const appRestLines: Record<string, BothAnswers> = {};
      for (const version of versions) {
        bobRestLines[`v${version}`] = await expectBothAnswers(
          bobBrowser,
          bobRestSource,
          version,
          "lines",
          "Bob beside Alice's empty REST bucket"
        );
        appRestLines[`v${version}`] = await expectBothAnswers(
          page.context(),
          publicRestSource,
          version,
          "lines",
          "a PUBLIC source beside Alice's empty REST bucket"
        );
      }
      const bobBucket = await bucketOf(bob);
      expect(bobBucket.graphql.refused + bobBucket.core.refused, "Bob's refused requests").toBe(0);
      const bobReads = await bobCounter.reads();
      const appReads = await appCounter.reads();
      expect(
        bobReads.filter(
          (read) =>
            read.kind === "file" && read.token === `user:${bob.id}` && read.outcome === "answered"
        ).length,
        "Bob's uncached REST-step file reads that reached GitHub"
      ).toBeGreaterThan(0);
      expect(
        appReads.filter(
          (read) =>
            read.kind === "file" && read.token === "installation" && read.outcome === "answered"
        ).length,
        "the App's uncached REST-step file reads that reached GitHub"
      ).toBeGreaterThan(0);
      const after = await fakeGithubOAuth();
      expect(
        bobBucket.graphql.used + bobBucket.core.used,
        "Bob's REST-step GitHub cost receipt"
      ).toBeGreaterThan(
        (before.buckets[String(bob.id)]?.graphql.used ?? 0) +
          (before.buckets[String(bob.id)]?.core.used ?? 0)
      );
      expect(
        Object.values(after.installation_buckets).reduce((sum, bucket) => sum + bucket.used, 0),
        "the App's REST-step GitHub cost receipt"
      ).toBeGreaterThan(
        Object.values(before.installation_buckets).reduce((sum, bucket) => sum + bucket.used, 0)
      );
      for (const [installation, bucket] of Object.entries(after.installation_buckets)) {
        expect(bucket.refused, `refused requests of installation ${installation}`).toBe(0);
      }
      const scopes = await expectRateScopesClean("the REST step");
      expect(scopes, "the REST step's recorded rate scopes").toContain(`user:${alice.id}`);
      await test.info().attach("rest-step-github-reads-and-costs", {
        body: JSON.stringify({
          appReads,
          bobReads,
          costs: {
            aliceAfter: after.buckets[String(alice.id)],
            aliceBefore: restBefore.buckets[String(alice.id)],
            appAfter: after.installation_buckets,
            appBefore: before.installation_buckets,
            bobAfter: after.buckets[String(bob.id)],
            bobBefore: before.buckets[String(bob.id)],
          },
          lines: { alice: aliceRestLines, app: appRestLines, bob: bobRestLines },
          scopes,
        }),
        contentType: "application/json",
      });
      // With her REST bucket refilled, Alice links and reads again.
      await setFakeGithubRate({ core_remaining: 5000, login: alice.login });
      // Dispatch keeps the limit her refused REST proof recorded until GitHub's reset time, and no
      // test hook moves that time: end it as the reset would.
      expect(
        await sql(
          "with reset as (update github_rate_limits set until = clock_timestamp() - interval '1 second' " +
            `where scope = 'user:${alice.id}' returning scope) select count(*) from reset`
        ),
        "Alice's retained REST limit at the provider reset"
      ).toBe("1");
      await linkThroughSettings(page, alice);
      await expectBoth(
        page.context(),
        aliceSource,
        2,
        "lines",
        "Alice once her buckets are full again"
      );
    });
  } finally {
    await bobBrowser.close();
  }
});

// SLOW(>=2s): empties Alice's buckets, expires her token so a successor is needed, then expires it again.
test("token rotation preserves the numeric-user quota", async ({ page }) => {
  const alice = githubUsers.alice;
  const bob = githubUsers.bob;
  const sources = await seedSources([
    { label: "warm", visibility: "PRIVATE" },
    { label: "exhausted", visibility: "PRIVATE" },
    { label: "later", visibility: "PRIVATE" },
  ]);
  const [warm, exhausted, later] = sources;
  if (warm === undefined || exhausted === undefined || later === undefined)
    throw new Error("three sources");
  for (const source of sources) await projectNaming(source.repo, "everyone");
  await seedGithubLinking([
    withReads(
      alice,
      sources.map((source) => source.repo)
    ),
    withReads(bob, [later.repo]),
  ]);
  await linkThroughSettings(page, alice);
  const before = await fakeGithubOAuth();
  const warmLines = await expectBothAnswers(
    page.context(),
    warm,
    1,
    "lines",
    "Alice with her buckets full"
  );
  const firstToken = await latestToken(alice.login);

  // GitHub empties both of Alice's numeric user's buckets, and her token's life runs out at GitHub
  // and in Dispatch: the next request for her needs a successor, and Dispatch has not yet seen
  // the empty buckets, so it must make that request to learn of them.
  await setFakeGithubRate({ core_remaining: 0, graphql_remaining: 0, login: alice.login });
  expect(await expireFakeGithubAccessTokens(alice.login), "tokens GitHub expired").toBeGreaterThan(
    0
  );
  await ageGithubState({ expiresInMs: -minutes(1), githubUserId: alice.id, kind: "token" });
  const counter = await previewCounter(exhausted.repo);
  const exhaustedLines = await expectBothAnswers(
    page.context(),
    exhausted,
    1,
    "none",
    "Alice under a successor token, her user's buckets empty"
  );
  const oauth = await fakeGithubOAuth();
  expect(
    oauth.refreshes.map(({ outcome }) => outcome),
    "the refresh that minted the successor"
  ).toEqual(["rotated"]);
  const successor = await latestToken(alice.login);
  expect(successor, "the successor token's sequence").toBeGreaterThan(firstToken);
  const attempts = (await counter.reads()).filter((read) => read.user_id === alice.id);
  expect(attempts.length, "requests made for Alice after her token expired").toBeGreaterThan(0);
  expect(
    attempts.map(({ outcome, token_sequence }) => ({ outcome, token_sequence })),
    "every request for Alice used the successor, and GitHub refused it: the rotation minted no fresh quota"
  ).toEqual(attempts.map(() => ({ outcome: "rate_limited", token_sequence: successor })));
  const refusedOnceLearned =
    (await bucketOf(alice)).graphql.refused + (await bucketOf(alice)).core.refused;
  const scopesOnceLearned = await expectRateScopesClean("the successor's refusals");

  // Dispatch now knows the numeric user's buckets are empty until GitHub's reset: under the
  // successor and under any later token, it asks GitHub nothing more for her.
  expect(
    await expireFakeGithubAccessTokens(alice.login),
    "the successor tokens GitHub expired"
  ).toBeGreaterThan(0);
  await ageGithubState({ expiresInMs: -minutes(1), githubUserId: alice.id, kind: "token" });
  const laterCounter = await previewCounter(later.repo);
  const laterLines: Record<string, BothAnswers> = {};
  for (const version of versions) {
    laterLines[`v${version}`] = await expectBothAnswers(
      page.context(),
      later,
      version,
      "none",
      "Alice once her numeric user's buckets are known empty"
    );
  }
  // The successor's own life ran out after Dispatch recorded the empty buckets, so the token these
  // reads were made for is a third one, minted inside the recorded limit.
  const postLimit = await fakeGithubOAuth();
  expect(
    postLimit.refreshes.map(({ outcome }) => outcome),
    "the refreshes that minted the successor and the token after it"
  ).toEqual(["rotated", "rotated"]);
  const postLimitToken = await latestToken(alice.login);
  expect(postLimitToken, "the sequence of the token minted inside the limit").toBeGreaterThan(
    successor
  );
  expect(
    (await laterCounter.reads()).filter((read) => read.user_id === alice.id),
    "requests made for Alice's numeric user once its buckets were known empty"
  ).toEqual([]);
  const aliceBucket = await bucketOf(alice);
  expect(
    aliceBucket.graphql.refused + aliceBucket.core.refused,
    "requests GitHub refused Alice since"
  ).toBe(refusedOnceLearned);
  expect(
    await expectRateScopesClean("the token minted inside the limit"),
    "the rate scopes once a token was minted inside the limit"
  ).toEqual(scopesOnceLearned);

  const bobBrowser = await readerBrowser(page, verifiedPeople.bob, bob);
  try {
    const bobBefore = await fakeGithubOAuth();
    const bobLines = await expectBothAnswers(
      bobBrowser,
      later,
      2,
      "lines",
      "Bob, whose numeric user has its own buckets"
    );
    const bobBucket = await bucketOf(bob);
    expect(bobBucket.graphql.refused + bobBucket.core.refused, "Bob's refused requests").toBe(0);
    const after = await fakeGithubOAuth();
    await test.info().attach("token-rotation-github-counters-and-lines", {
      body: JSON.stringify({
        costs: {
          aliceAfter: after.buckets[String(alice.id)],
          aliceBefore: before.buckets[String(alice.id)],
          aliceOnceLearned: oauth.buckets[String(alice.id)],
          appAfter: after.installation_buckets,
          appBefore: before.installation_buckets,
          bobAfter: after.buckets[String(bob.id)],
          bobBefore: bobBefore.buckets[String(bob.id)],
        },
        lines: { bob: bobLines, exhausted: exhaustedLines, later: laterLines, warm: warmLines },
        reads: { exhausted: await counter.reads(), later: await laterCounter.reads() },
        refreshes: postLimit.refreshes,
        scopes: scopesOnceLearned,
        tokens: { first: firstToken, postLimit: postLimitToken, successor },
      }),
      contentType: "application/json",
    });
  } finally {
    await bobBrowser.close();
  }
});

/** The delivery body of `action` for `source`. */
function eventFor(source: Source, action: "privatized" | "publicized" = "privatized") {
  return repositoryEvent(action, {
    databaseId: source.databaseId,
    fullName: source.repo,
    nodeId: source.nodeId,
  });
}

/** Posts `body` and waits for its durable application. */
async function deliverAndApply(
  event: "repository" | "installation" | "installation_repositories" | "github_app_authorization",
  body: Record<string, unknown>,
  options: { readonly delivery?: string; readonly timeout?: number } = {}
): Promise<string> {
  const posted = await postDelivery(event, body, options);
  expect(posted.status, `the listener's answer to ${event} delivery ${posted.delivery}`).toBe(200);
  await waitForApplied(posted.delivery, options.timeout);
  return posted.delivery;
}

/** One event a page's live socket carried: its id in the feed (`LiveEventFrame.id`), its type and
 *  its payload's id (null for a payload with none). */
interface CarriedEvent {
  readonly feed: number;
  readonly id: string | null;
  readonly type: string;
}

/** Every event `page`'s live socket carries from its next navigation on, in arrival order. */
function liveEvents(page: Page): readonly CarriedEvent[] {
  const carried: CarriedEvent[] = [];
  page.on("websocket", (socket) => {
    if (!isLiveSocket(socket)) return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(
        typeof payload === "string" ? payload : payload.toString("utf8")
      ) as {
        readonly type?: string;
        readonly id?: unknown;
        readonly event?: { readonly type?: string; readonly payload?: { readonly id?: unknown } };
      };
      if (
        frame.type !== "event" ||
        typeof frame.id !== "string" ||
        typeof frame.event?.type !== "string"
      ) {
        return;
      }
      const id = frame.event.payload?.id;
      carried.push({
        feed: Number(frame.id),
        id: typeof id === "string" ? id : null,
        type: frame.event.type,
      });
    });
  });
  return carried;
}

/** The control of a row whose open page hears nothing of a delivery: a comment committed in
 *  `issue`, an issue the page does not show, once the delivery was applied, reaches the page's
 *  live socket (`carried`, from `liveEvents`). The feed carries a page its events in id order, so
 *  an event the delivery's application appended, whose id is lower than the comment's, reached
 *  the page before it. Once the comment's event has arrived, neither the socket nor the log from
 *  `head`, the events' head read before the delivery, to that event holds a `withheld` event. */
async function laterEventReaches(
  carried: readonly CarriedEvent[],
  issue: string,
  head: number,
  withheld: string
): Promise<void> {
  const later = await createComment(issue, { body: "Committed after the delivery." });
  const reached = () =>
    carried.find((event) => event.type === "comment.created" && event.id === later.id)?.feed;
  await expect
    .poll(reached, { message: "the later comment's event on the open page's live socket" })
    .toBeDefined();
  const feed = reached() ?? 0;
  expect(
    feed,
    "the later comment's id in the feed, past its head before the delivery"
  ).toBeGreaterThan(head);
  expect(
    carried.map((event) => event.type),
    "the events the open page's live socket carried"
  ).not.toContain(withheld);
  const logged = (
    await sql(`select type from events where id > ${head} and id <= ${feed} order by id`)
  ).split("\n");
  expect(logged, "the events committed from the delivery to the later comment").toContain(
    "comment.created"
  );
  expect(logged, "the events committed from the delivery to the later comment").not.toContain(
    withheld
  );
}

// SLOW(>=2s): warms two PUBLIC sources and an open page, privatizes one through the listener, watches the page until a later event reaches it and reloads it.
test("signed privatization refuses public previews on both processes, and an open page keeps its drawn one until it reloads", async ({
  page,
}) => {
  await waitForListener();
  const [changed, untouched] = await seedSources([
    { label: "privatized", visibility: "PUBLIC" },
    { label: "untouched", visibility: "PUBLIC" },
  ]);
  if (changed === undefined || untouched === undefined) throw new Error("two sources");
  const project = await projectNaming(changed.repo, "alice");
  await projectNaming(untouched.repo, "alice");
  for (const version of versions) {
    await expectBoth(page.context(), changed, version, "lines", "the warm source to be privatized");
    await expectBoth(page.context(), untouched, version, "lines", "the warm untouched source");
  }
  const href = linkOf(changed);
  // From the page's first navigation on: the events its live socket carries, its reads of the
  // source and the answers it handled.
  const carried = liveEvents(page);
  const asked = snippetRequests(page, changed.repo);
  await watchSnippetAnswers(page.context());
  const open = await drawLinks(page, project, [href]);
  const figure = open.scope.locator("figure[data-github-snippet]");
  // Whether the drawn figure leaves the page at any moment, as a page told of the change removes it.
  await page.evaluate((selector) => {
    const slot = window as unknown as { __figureLeft?: boolean };
    slot.__figureLeft = false;
    new MutationObserver(() => {
      if (document.querySelector(selector) === null) slot.__figureLeft = true;
    }).observe(document, { childList: true, subtree: true });
  }, `[data-turn="comment:${open.comment}"] figure[data-github-snippet]`);
  // An issue the page does not show, whose comment after the delivery shows the live socket
  // carried the page every event before it.
  const elsewhere = await createIssue({ force: true, project, title: "After the privatization" });
  const generation = await githubAuthority({ kind: "generation", repository: changed.repo });
  const head = Number(await sql("select coalesce(max(id), 0) from events"));

  await patchFakeGithubRepo(changed.repo, { visibility: "PRIVATE" });
  const delivery = await deliverAndApply("repository", eventFor(changed));
  expect(await appliedEffects(delivery), "the privatization's committed effects").toBeGreaterThan(
    0
  );

  // F0 appends no github_repository.invalidated (applyGitHubAuthority,
  // delivery/github_authority.go), the page's only signal to drop a snippet it drew
  // (web/src/api/event-feed.ts): a later event reaches the open page with none before it, and the
  // page keeps its figure.
  await laterEventReaches(carried, elsewhere.key, head, "github_repository.invalidated");
  await expect(figure).toHaveCount(1);
  await expect(figure.locator(`figcaption a[href="${href}"]`)).toHaveCount(1);
  expect(
    await page.evaluate(() => {
      const slot = window as unknown as { __figureLeft?: boolean };
      return slot.__figureLeft;
    }),
    "the open page's figure left at any moment from the delivery to the later event"
  ).toBe(false);

  // A reload keeps nothing: the page reads the link again, Dispatch refuses the read (200 with
  // a null snippet), and the link draws plain. The answer is read where the route fetches it and
  // hands it to the page, as this file's other rows read the page's answers: Chromium does not
  // always keep the body of a page's own read for `response.json()`, which then fails with "No data
  // found for resource with given identifier".
  const readsBefore = asked.length;
  const refusal = Promise.withResolvers<{ body: unknown; status: number }>();
  const readRoute = (url: URL) => url.pathname.endsWith(`/repositories/${changed.repo}/snippet`);
  await page.route(readRoute, async (route) => {
    const response = await route.fetch();
    const body: unknown = await response.json();
    await route.fulfill({ response });
    refusal.resolve({ body, status: response.status() });
  });
  await page.reload();
  const reloaded = await expandedComment(page, open.comment);
  const answer = await refusal.promise;
  await page.unroute(readRoute);
  expect(answer.status, "the reloaded page's read of the link").toBe(200);
  expect(answer.body, "the reloaded page's read of the link").toEqual({ snippet: null });
  await snippetAnswersHandled(page);
  expect(asked.length, "the reloaded page's reads of the link").toBeGreaterThan(readsBefore);
  await expect(reloaded.locator("figure[data-github-snippet]")).toHaveCount(0);
  await expect(reloaded.locator(`a[href="${href}"]`)).toHaveCount(1);

  // A new read through the API is refused the same way by both processes, through each version,
  // with no repository id and no remaining authority beside it.
  for (const version of versions) {
    await expectBoth(
      page.context(),
      changed,
      version,
      "none",
      "the privatized source on both processes"
    );
    const read = await readSnippet(
      page.context(),
      changed.repo,
      { blob: blobOf(changed.commit, changed.paths[0]), from: 10, to: 12 },
      { version }
    );
    expect(
      {
        lines: read.lines,
        repositoryId: read.repositoryId,
        status: read.status,
        validityMs: read.validityMs,
      },
      `a read of the privatized source, /api/v${version}`
    ).toEqual({ lines: null, repositoryId: null, status: 200, validityMs: null });
  }
  // What refuses them: the delivery moved the repository's durable generation.
  expect(
    BigInt(await githubAuthority({ kind: "generation", repository: changed.repo })),
    "the repository's invalidation generation after the event"
  ).toBeGreaterThan(BigInt(generation));
  const untouchedReads = await previewCounter(untouched.repo);
  for (const version of versions) {
    await expectBoth(
      page.context(),
      untouched,
      version,
      "lines",
      "the untouched source after the event"
    );
  }
  expect(
    await untouchedReads.reads(),
    "GitHub requests of the source the event did not name"
  ).toEqual([]);
});

// SLOW(>=2s): privatizes a source, puts a duplicate of its stored envelope before the intake, then delivers a stale publicized.
test("duplicate and delayed publicized events never grant source", async ({ page }) => {
  await waitForListener();
  const [source] = await seedSources([{ label: "duplicate", visibility: "PUBLIC" }]);
  if (source === undefined) throw new Error("one source seeded");
  await projectNaming(source.repo, "alice");
  await expectBoth(page.context(), source, 1, "lines", "the warm source");
  await patchFakeGithubRepo(source.repo, { visibility: "PRIVATE" });
  const first = await deliverAndApply("repository", eventFor(source));
  const effects = await appliedEffects(first);
  const generation = await githubAuthority({ kind: "generation", repository: source.repo });
  await expectBoth(page.context(), source, 2, "none", "the privatized source");

  // The listener's own repeat of a delivery stops at JetStream's deduplication, so the duplicate
  // the intake must handle is put before it directly: the stored envelope again, under a message
  // id of its own, as a redelivery past the deduplication window would arrive.
  const nc = await stackBusConnection();
  try {
    const subject = repositoryTopic(source.repo);
    const stored = await storedEnvelope(nc, subject);
    const duplicate = await republishWithoutDedupe(nc, subject, stored);
    await waitForIntakeAck(nc, stored.stream, subject, duplicate);
    expect(
      await appliedEffects(first),
      "effects of the delivery once its duplicate reached the intake"
    ).toBe(effects);
    expect(
      await githubAuthority({ kind: "generation", repository: source.repo }),
      "the generation after the duplicate"
    ).toBe(generation);
  } finally {
    await nc.close();
  }

  // A publicized delivery GitHub sent before the privatization, arriving after it.
  const counter = await previewCounter(source.repo);
  await deliverAndApply("repository", eventFor(source, "publicized"));
  for (const version of versions) {
    await expectBoth(
      page.context(),
      source,
      version,
      "none",
      "the source after a delayed publicized"
    );
  }
  expect(
    (await counter.reads()).every((read) => read.token === "installation"),
    "the rechecks the publicized delivery may cause are GitHub's own visibility"
  ).toBe(true);
});

// SLOW(>=2s): holds a cold PUBLIC read at GitHub across a privatization.
test("a held public read cannot restore invalidated authority", async ({ page }) => {
  await waitForListener();
  const [source] = await seedSources([{ label: "held", visibility: "PUBLIC" }]);
  if (source === undefined) throw new Error("one source seeded");
  await projectNaming(source.repo, "alice");
  const read = await holdFakeGithub({ kind: "repository", limit: 1, repo: source.repo });
  try {
    const held = readSnippet(
      page.context(),
      source.repo,
      { blob: blobOf(source.commit, source.paths[0]), from: 10, to: 12 },
      {
        process: "a",
      }
    );
    await expect.poll(() => read.arrived(), "the cold read GitHub answered PUBLIC").toBe(1);
    await patchFakeGithubRepo(source.repo, { visibility: "PRIVATE" });
    await deliverAndApply("repository", eventFor(source));
    await read.release();
    expect(
      (await held).lines,
      "the held PUBLIC answer, arriving after the invalidation"
    ).toBeNull();
    for (const version of versions) {
      await expectBoth(
        page.context(),
        source,
        version,
        "none",
        "the source after the held read returned"
      );
    }
  } finally {
    await read.release();
  }
});

// SLOW(>=2s): holds a page's read of a PUBLIC source across a publicized delivery, a later event on its live socket, two redraws and a reload, through each API version.
test("an open page keeps its snippets across a publicized delivery, a held read's lines included, until a reload reads GitHub again", async ({
  page,
}) => {
  await waitForListener();
  const sources = await seedSources(
    versions.map((version) => ({ label: `remount-v${version}`, visibility: "PUBLIC" as const }))
  );
  await watchSnippetAnswers(page.context());
  // From the page's first navigation on: the events its live socket carries.
  const carried = liveEvents(page);
  for (const [index, source] of sources.entries()) {
    const version = versions[index];
    if (version === undefined) throw new Error("one version per source");
    await test.step(`a read held across a publicized delivery through /api/v${version}`, async () => {
      const project = await projectNaming(source.repo, "alice");
      // An issue the page does not show, whose comment after the delivery shows the live socket
      // carried the page every event before it.
      const elsewhere = await createIssue({
        force: true,
        project,
        title: "After the publicized delivery",
      });
      const warm = linkOf(source);
      const held = `https://github.com/${source.repo}/blob/${source.commit}/${source.paths[0]}#L13-L15`;
      const figureOf = (scope: Locator, href: string) =>
        scope.locator(`figure[data-github-snippet]:has(figcaption a[href="${href}"])`);
      const line13 = linesOf(13, 13)[0] ?? "";
      // The page's first read of `held` is answered by Dispatch at once and held in the page's
      // network, its lines replaced with marked ones, so that the answer is one the page could
      // only have drawn or kept from that read. Every other read reaches Dispatch.
      const marked = ["held 13", "held 14", "held 15"];
      const markedLine = marked[0] ?? "";
      const fetched = Promise.withResolvers<unknown>();
      const gate = Promise.withResolvers<void>();
      const heldServed = Promise.withResolvers<void>();
      let first = true;
      const sourceRoute = (url: URL) =>
        url.pathname.endsWith(`/repositories/${source.repo}/snippet`);
      const hold = async (route: Route) => {
        const response = await answerThrough(route, version);
        if (!first || new URL(route.request().url()).searchParams.get("from") !== "13") {
          await route.fulfill({ response });
          return;
        }
        first = false;
        const answer = (await response.json()) as { snippet: { lines: string[] } | null };
        fetched.resolve(answer);
        await gate.promise;
        const body = JSON.stringify({
          ...answer,
          snippet: answer.snippet && { ...answer.snippet, lines: marked },
        });
        try {
          await route.fulfill({ body, response });
        } finally {
          heldServed.resolve();
        }
      };
      await page.route(sourceRoute, hold);
      const asked = snippetRequests(page, source.repo);
      const readsOf = (from: number) =>
        asked.filter((query) => new URLSearchParams(query).get("from") === String(from)).length;
      try {
        const drawn = await drawLinks(page, project, [warm, held], 1);
        expect(await fetched.promise, "the held answer, made before the delivery").toEqual(
          expect.objectContaining({ snippet: expect.objectContaining({ lines: linesOf(13, 15) }) })
        );

        // A publicized delivery ends the repository's authority while GitHub still answers PUBLIC.
        // F0 appends no github_repository.invalidated (applyGitHubAuthority,
        // delivery/github_authority.go), so a later event reaches the page with none before it,
        // and the page keeps the warm figure.
        const generation = await githubAuthority({ kind: "generation", repository: source.repo });
        const head = Number(await sql("select coalesce(max(id), 0) from events"));
        await deliverAndApply("repository", eventFor(source, "publicized"));
        expect(
          BigInt(await githubAuthority({ kind: "generation", repository: source.repo })),
          "the repository's invalidation generation after the event"
        ).toBeGreaterThan(BigInt(generation));
        await laterEventReaches(carried, elsewhere.key, head, "github_repository.invalidated");
        await expect(figureOf(drawn.scope, warm)).toHaveCount(1);
        expect(
          [readsOf(10), readsOf(13)],
          "reads of the two drawn links after the delivery"
        ).toEqual([1, 1]);

        // A new mount of the same links reads nothing: the warm link draws what the page kept, and
        // the held link waits on the read begun before the delivery.
        const card = await redrawComment(page, drawn);
        await expect(figureOf(card, warm)).toHaveCount(1);
        await expect(figureOf(card, held)).toHaveCount(0);
        expect([readsOf(10), readsOf(13)], "reads once the links mounted again").toEqual([1, 1]);

        // The held answer arrives and the page draws its lines, which it cannot tell from current
        // ones; a third mount draws both links from what the page kept, with no read.
        gate.resolve();
        await snippetAnswersHandled(page);
        await expect(figureOf(card, held)).toContainText(markedLine);
        const again = await redrawComment(page, drawn);
        await expect(figureOf(again, held)).toContainText(markedLine);
        await expect(figureOf(again, warm)).toHaveCount(1);
        expect([readsOf(10), readsOf(13)], "reads after the held answer and a third mount").toEqual(
          [1, 1]
        );

        // A reload keeps nothing: both links read again, Dispatch asks GitHub again under the moved
        // generation, and GitHub's PUBLIC answer draws the current lines.
        const github = await previewCounter(source.repo);
        await page.reload();
        const reloaded = await expandedComment(page, drawn.comment);
        await expect(figureOf(reloaded, held)).toContainText(line13);
        await expect(figureOf(reloaded, held)).not.toContainText(markedLine);
        await expect(figureOf(reloaded, warm)).toHaveCount(1);
        await snippetAnswersHandled(page);
        expect([readsOf(10), readsOf(13)], "reads once the page reloaded").toEqual([2, 2]);
        const rechecks = await github.reads();
        expect(
          rechecks.length,
          `GitHub requests of the reloaded page's reads: ${JSON.stringify(rechecks)}`
        ).toBeGreaterThan(0);
        expect(
          rechecks.every((read) => read.token === "installation"),
          "the rechecks the moved generation causes are GitHub's own visibility"
        ).toBe(true);
      } finally {
        // The held read is answered before its route goes, so no handler is left mid-answer.
        gate.resolve();
        if (!first) await heldServed.promise;
        await page.unroute(sourceRoute, hold);
      }
      await expectForwardedThrough(source.repo, version, asked.length);
    });
  }
});

// SLOW(>=2s): ends one process's listener and holds it off across a privatization, then withholds every notification from both across another.
test("missed notification and reconnect use durable invalidation", async ({ page }) => {
  await waitForListener();
  const [source, withheld] = await seedSources([
    { label: "missed", visibility: "PUBLIC" },
    { label: "withheld", visibility: "PUBLIC" },
  ]);
  if (source === undefined || withheld === undefined) throw new Error("two sources seeded");
  for (const seeded of [source, withheld]) {
    await projectNaming(seeded.repo, "alice");
    for (const version of versions)
      await expectBoth(page.context(), seeded, version, "lines", `the warm ${seeded.repo}`);
  }

  await test.step("one process's listener disconnected across the update", async () => {
    // A listener ended by an earlier row redials after its backoff, so both are waited for.
    let listeners: ListenerBackend[] = [];
    await expect
      .poll(
        async () => {
          listeners = await listenerBackends();
          return (
            listeners.length === 2 &&
            new Set(listeners.map(({ name }) => name)).size === 2 &&
            listeners.every(({ listening }) => listening)
          );
        },
        { message: "one standing LISTEN of each process", timeout: 15_000 }
      )
      .toBe(true);
    const [connected, target] = listeners;
    if (connected === undefined || target === undefined) throw new Error("two listeners");
    // The gate below holds every new unnamed login, so both processes' pools take their
    // connections now: the reads and the application during the outage reuse them.
    await Promise.all(Array.from({ length: 4 }, () => bothLines(page.context(), source, 1)));
    const generation = await githubAuthority({ kind: "generation", repository: source.repo });
    const outage = await disconnectListener(target, connected);
    try {
      await patchFakeGithubRepo(source.repo, { visibility: "PRIVATE" });
      await deliverAndApply("repository", eventFor(source));
      expect(
        BigInt(await githubAuthority({ kind: "generation", repository: source.repo })),
        "the repository's durable generation once the update applied"
      ).toBeGreaterThan(BigInt(generation));
      await outage.expectOutage("once the update applied");
      for (const version of versions) {
        await expectBoth(
          page.context(),
          source,
          version,
          "none",
          "both processes while one listener is disconnected"
        );
      }
      await outage.expectOutage("once both processes answered");
      await outage.reconnect();
      for (const version of versions) {
        await expectBoth(
          page.context(),
          source,
          version,
          "none",
          "both processes once the listener reconnected"
        );
      }
    } finally {
      await outage.release();
    }
  });

  await test.step("every notification withheld from both processes", async () => {
    const blackout = await notificationBlackout();
    try {
      const before = await blackout.stats();
      await patchFakeGithubRepo(withheld.repo, { visibility: "PRIVATE" });
      await deliverAndApply("repository", eventFor(withheld));
      // The applier's hint is withheld from both processes, which still serve: whichever process
      // applied the delivery, neither heard of it.
      for (const version of versions) {
        await expectBoth(
          page.context(),
          withheld,
          version,
          "none",
          "both processes while every notification is withheld"
        );
      }
      const during = await blackout.stats();
      expect(during.blackout, "the relay's blackout across the reads").toBe(true);
      expect(during.dropped, "notifications the relay withheld after the delivery").toBeGreaterThan(
        before.dropped
      );
      expect(during.forwarded, "notifications the relay passed during the blackout").toBe(
        before.forwarded
      );
    } finally {
      await blackout.end();
    }
    expect(
      await reconnectListeners(),
      "the LISTEN connections ended so both reconnect"
    ).toBeGreaterThan(0);
    for (const version of versions) {
      await expectBoth(
        page.context(),
        withheld,
        version,
        "none",
        "both processes once they reconnected"
      );
    }
  });
});

// SLOW(>=2s): renames, transfers, deletes and uninstalls four warm sources through the listener.
test("renamed transferred deleted and uninstalled repositories end warm authority", async ({
  page,
}) => {
  await waitForListener();
  const sources = await seedSources([
    { label: "renamed", visibility: "PUBLIC" },
    { label: "transferred", visibility: "PUBLIC" },
    { label: "deleted", visibility: "PUBLIC" },
    { label: "removed", visibility: "PUBLIC" },
    { label: "uninstalled", visibility: "PUBLIC" },
  ]);
  const [renamed, transferred, deleted, removed, uninstalled] = sources;
  if (
    renamed === undefined ||
    transferred === undefined ||
    deleted === undefined ||
    removed === undefined ||
    uninstalled === undefined
  ) {
    throw new Error("five sources");
  }
  for (const source of sources) await projectNaming(source.repo, "alice");
  for (const source of sources)
    await expectBoth(page.context(), source, 1, "lines", `the warm ${source.repo}`);
  const generations = new Map<string, string>();
  for (const source of sources) {
    generations.set(
      source.repo,
      await githubAuthority({ kind: "generation", repository: source.repo })
    );
  }
  const suffix = randomBytes(3).toString("hex");
  const as = (source: Source, fullName: string) => ({
    databaseId: source.databaseId,
    fullName,
    nodeId: source.nodeId,
  });

  const newName = `acme/renamed-to-${suffix}`;
  await renameFakeGithubRepo(renamed.repo, newName);
  await deliverAndApply(
    "repository",
    repositoryEvent("renamed", as(renamed, newName), { from: renamed.repo })
  );

  const newOwner = `elsewhere-${suffix}/${transferred.repo.split("/")[1] ?? ""}`;
  await renameFakeGithubRepo(transferred.repo, newOwner);
  await deliverAndApply(
    "repository",
    repositoryEvent("transferred", as(transferred, newOwner), { from: transferred.repo })
  );

  await deleteFakeGithubRepo(deleted.repo);
  await deliverAndApply("repository", repositoryEvent("deleted", as(deleted, deleted.repo)));

  // The App's installation loses one repository, then is deleted with another: neither has a
  // credential any reader of Alice's has, so no authority stands once the decisions are gone.
  await patchFakeGithubRepo(removed.repo, { installation_missing: true });
  await deliverAndApply(
    "installation_repositories",
    installationEvent("installation_repositories.removed", 4900, [as(removed, removed.repo)])
  );
  await patchFakeGithubRepo(uninstalled.repo, { installation_missing: true });
  await deliverAndApply(
    "installation",
    installationEvent("installation.deleted", 4900, [as(uninstalled, uninstalled.repo)])
  );

  for (const source of sources) {
    expect(
      BigInt(await githubAuthority({ kind: "generation", repository: source.repo })),
      `the invalidation generation of ${source.repo} after its event`
    ).toBeGreaterThan(BigInt(generations.get(source.repo) ?? "0"));
    for (const version of versions) {
      await expectBoth(
        page.context(),
        source,
        version,
        "none",
        `${source.repo} once its event applied`
      );
    }
  }
});

// SLOW(>=2s): links two GitHub users, revokes one's authorization through the listener.
test("revocation ends matching accounts only", async ({ page }) => {
  await waitForListener();
  const alice = githubUsers.alice;
  const bob = githubUsers.bob;
  const [source] = await seedSources([{ label: "revoked", visibility: "PRIVATE" }]);
  if (source === undefined) throw new Error("one source seeded");
  await projectNaming(source.repo, "everyone");
  await seedGithubLinking([withReads(alice, [source.repo]), withReads(bob, [source.repo])]);
  await linkThroughSettings(page, alice);
  const bobBrowser = await readerBrowser(page, verifiedPeople.bob, bob);
  try {
    await expectBoth(page.context(), source, 1, "lines", "Alice's warm proof");
    await expectBoth(bobBrowser, source, 1, "lines", "Bob's warm proof");
    const aliceBefore = await githubAccount(page.context());
    const bobBefore = await githubAccount(bobBrowser);

    await deliverAndApply("github_app_authorization", authorizationRevoked(alice));
    const counter = await previewCounter(source.repo);
    for (const version of versions) {
      await expectBoth(page.context(), source, version, "none", "Alice once she revoked the App");
      await expectBoth(bobBrowser, source, version, "lines", "Bob beside Alice's revocation");
    }
    const aliceAfter = await githubAccount(page.context());
    expect(aliceAfter.state, "Alice's account once she revoked the App").not.toBe("connected");
    expect(BigInt(aliceAfter.connection_generation)).toBeGreaterThan(
      BigInt(aliceBefore.connection_generation)
    );
    expect(await githubAccount(bobBrowser), "Bob's account beside the revocation").toEqual(
      bobBefore
    );
    expect(
      (await counter.reads()).filter((read) => read.user_id === bob.id),
      "requests Bob's proof needed again after Alice's revocation"
    ).toEqual([]);
    expect(
      (await counter.reads()).filter((read) => read.user_id === alice.id),
      "requests made with the revoked authorization, refused ones included"
    ).toEqual([]);
  } finally {
    await bobBrowser.close();
  }
});

// SLOW(>=2s): posts a privatization signed with another secret, then a valid barrier delivery.
test("an invalid signature changes no authority", async ({ page }) => {
  await waitForListener();
  const [source, barrierSource] = await seedSources([
    { label: "forged", visibility: "PUBLIC" },
    { label: "barrier", visibility: "PUBLIC" },
  ]);
  if (source === undefined || barrierSource === undefined) throw new Error("two sources");
  await projectNaming(source.repo, "alice");
  await expectBoth(page.context(), source, 1, "lines", "the warm source");
  const generation = await githubAuthority({ kind: "generation", repository: source.repo });
  await patchFakeGithubRepo(source.repo, { visibility: "PRIVATE" });
  const forged = await postDelivery("repository", eventFor(source), {
    secret: "linux-3130-another-throwaway-secret",
  });
  expect(forged.status, "the listener's answer to a wrong signature").toBe(401);
  await deliverAndApply("repository", eventFor(barrierSource));
  expect(await appliedEffects(forged.delivery), "effects of the forged delivery").toBe(0);
  expect(
    await githubAuthority({ kind: "generation", repository: source.repo }),
    "the generation the forgery named"
  ).toBe(generation);
  const counter = await previewCounter(source.repo);
  for (const version of versions) {
    await expectBoth(
      page.context(),
      source,
      version,
      "lines",
      "the source the forged delivery named"
    );
  }
  expect(await counter.reads(), "GitHub requests the forged delivery caused").toEqual([]);
});

// SLOW(>=2s): holds a privatization's durable write failed across a restart of both processes, then releases it.
test("failed durable application is retried before acknowledgement", async ({ page }) => {
  // Two process restarts and the redeliveries they wait for, beside the row's own work.
  test.slow();
  await waitForListener();
  const [source] = await seedSources([{ label: "retried", visibility: "PUBLIC" }]);
  if (source === undefined) throw new Error("one source seeded");
  await projectNaming(source.repo, "alice");
  await expectBoth(page.context(), source, 1, "lines", "the warm source");
  const delivery = randomUUID();
  const failure = await failApplicationUntilReleased(delivery);
  const nc = await stackBusConnection();
  try {
    await patchFakeGithubRepo(source.repo, { visibility: "PRIVATE" });
    const posted = await postDelivery("repository", eventFor(source), { delivery });
    expect(posted.status, "the listener's answer to the delivery").toBe(200);
    const subject = repositoryTopic(source.repo);
    const stored = await storedEnvelope(nc, subject);
    await expect
      .poll(() => failure.attempts(), {
        message: "durable writes the delivery reached",
        timeout: 60_000,
      })
      .toBeGreaterThan(0);
    // Held failed, the delivery stays unacknowledged: no intake durable has acknowledged it.
    for (const info of await intakeConsumers(nc, stored.stream, subject)) {
      expect(
        info.ack_floor.stream_seq,
        `${info.name}'s acknowledgment while the write fails`
      ).toBeLessThan(stored.seq);
    }
    expect(await appliedEffects(delivery), "effects of the delivery while its write fails").toBe(0);

    // Both processes stop and start again, so nothing either held in memory survives: only a
    // delivery JetStream still holds unacknowledged can reach the write again.
    const beforeRestart = await failure.attempts();
    for (const target of ["a", "b"] as const) {
      await stopProcess(target);
      await startProcess(target);
    }
    await expect
      .poll(() => failure.attempts(), {
        message: "durable writes the redelivery reached after both restarts",
        timeout: 120_000,
      })
      .toBeGreaterThan(beforeRestart);
    for (const info of await intakeConsumers(nc, stored.stream, subject)) {
      expect(
        info.ack_floor.stream_seq,
        `${info.name}'s acknowledgment after the restarts`
      ).toBeLessThan(stored.seq);
    }
    expect(
      await appliedEffects(delivery),
      "effects of the delivery while its write still fails"
    ).toBe(0);

    await failure.release();
    await waitForApplied(delivery, 120_000);
    await waitForIntakeAck(nc, stored.stream, subject, stored.seq);
    for (const version of versions) {
      await expectBoth(
        page.context(),
        source,
        version,
        "none",
        "the source once the redelivered privatization applied"
      );
    }
  } finally {
    await nc.close();
    await failure.remove();
    await restoreProcesses();
  }
});
