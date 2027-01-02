// How a commit gets onto the service's disk: the caller's token fetches its ancestry into the commits-only mirror and its
// tree into the shallow object store (inside the request), and the checkout is then made locally with no token. The
// checkout's index and working tree equal those of `git clone` + `git checkout <commit>`.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { createStore } from "../src/store.mjs";
import { createTrees } from "../src/trees.mjs";
import { fakeGitHub, GIT_ENV, git, tmpdir, upstream } from "./helpers.mjs";

const REPO = "github.com/cybermonklabs/legion";
const ID = 1146927990;
const TOKEN = "ghs_tree_reader_token";
let gh;
let up;
let store;
let trees;

before(async () => {
  const root = tmpdir("cgq-gh.");
  up = upstream(root);
  gh = await fakeGitHub(root, { [TOKEN]: "*" });
  store = createStore({ dataRoot: tmpdir("cgq-data.") });
  trees = createTrees({ store, gitBase: gh.base });
});
after(() => gh.close());

function listing(dir) {
  const files = execFileSync("git", ["-C", dir, "ls-files", "-s"], {
    env: GIT_ENV,
    encoding: "utf8",
  });
  const contents = files
    .split("\n")
    .filter(Boolean)
    .map((line) => line.split("\t")[1])
    .map((f) => [f, fs.readFileSync(path.join(dir, f), "utf8")]);
  return { files, contents };
}

test("a fetched commit checks out with the index and files of git clone + git checkout", async () => {
  const { c2 } = up.commits;
  const fetched = await trees.ensureCommit({
    repo: REPO,
    repositoryId: ID,
    commit: c2,
    token: TOKEN,
  });
  assert.deepEqual(fetched, { ok: true });
  const staging = store.newStaging(ID, c2);
  const checkout = await trees.makeCheckout({
    repositoryId: ID,
    commit: c2,
    staging,
    name: "legion",
  });
  assert.equal(checkout, path.join(staging, "legion"));
  assert.equal(git(checkout, "rev-parse", "HEAD"), c2);
  assert.equal(git(checkout, "status", "--porcelain", "--ignored"), "");
  const clone = path.join(tmpdir("cgq-clone."), "legion");
  execFileSync("git", ["clone", "--quiet", up.bare, clone], { env: GIT_ENV });
  git(clone, "checkout", "--quiet", "--detach", c2);
  assert.deepEqual(listing(checkout), listing(clone));
});

test("a pull request head and a later main commit are fetched into the same stores", async () => {
  const { pr, c3 } = up.commits;
  for (const commit of [pr, c3]) {
    assert.deepEqual(
      await trees.ensureCommit({ repo: REPO, repositoryId: ID, commit, token: TOKEN }),
      { ok: true }
    );
    const staging = store.newStaging(ID, commit);
    const checkout = await trees.makeCheckout({
      repositoryId: ID,
      commit,
      staging,
      name: "legion",
    });
    assert.equal(git(checkout, "rev-parse", "HEAD"), commit);
  }
});

test("a commit that the repository does not have is 404", async () => {
  const got = await trees.ensureCommit({
    repo: REPO,
    repositoryId: ID,
    commit: "0123456789abcdef0123456789abcdef01234567",
    token: TOKEN,
  });
  assert.equal(got.ok, false);
  assert.equal(got.status, 404);
});

test("a token that GitHub rejects fetches nothing: 403", async () => {
  const got = await trees.ensureCommit({
    repo: REPO,
    repositoryId: ID,
    commit: up.commits.feature,
    token: "ghs_bad",
  });
  assert.equal(got.ok, false);
  assert.equal(got.status, 403);
});

test("the newest ready ancestor of a head is the ready commit nearest to it", async () => {
  const { c1, c2, c3, feature } = up.commits;
  await trees.ensureCommit({ repo: REPO, repositoryId: ID, commit: c3, token: TOKEN });
  await trees.ensureCommit({ repo: REPO, repositoryId: ID, commit: feature, token: TOKEN });
  assert.equal(await trees.newestReadyAncestor(ID, c3, [c1, feature]), c1);
  assert.equal(await trees.newestReadyAncestor(ID, c3, [c1, c2, feature]), c2);
  assert.equal(await trees.newestReadyAncestor(ID, c3, [feature]), null);
  assert.equal(await trees.newestReadyAncestor(ID, c3, [c3]), c3);
});

test("the tree of a fetched commit is read from the object store with no token: git's tree of that commit", async () => {
  const { c3, pr } = up.commits;
  await trees.ensureCommit({ repo: REPO, repositoryId: ID, commit: c3, token: TOKEN });
  assert.equal(await trees.treeOf(ID, c3), git(up.bare, "rev-parse", `${c3}^{tree}`));
  assert.notEqual(await trees.treeOf(ID, c3), git(up.bare, "rev-parse", `${pr}^{tree}`));
  assert.equal(await trees.treeOf(ID, "0123456789abcdef0123456789abcdef01234567"), null);
  assert.equal(await trees.treeOf(ID, `${c3}^{tree}`), null, "only a 40-hex commit ID is read");
  const tree = git(up.bare, "rev-parse", `${c3}^{tree}`);
  assert.equal(
    await trees.treeOf(ID, tree),
    null,
    "a tree's ID, in the store too, names no commit"
  );
  assert.equal(await trees.treeOf(1418087578, c3), null, "another repository's store");
});

test("an annotated tag's ID names no commit, though it peels to one: it has no tree here", async () => {
  const { c3 } = up.commits;
  await trees.ensureCommit({ repo: REPO, repositoryId: ID, commit: c3, token: TOKEN });
  const objects = store.objectsPath(ID);
  git(objects, "tag", "-a", "-m", "a tag of c3", "cgq-annotated", c3);
  const tag = git(objects, "rev-parse", "refs/tags/cgq-annotated");
  // The control: the ID is a tag object of its own, and it peels to c3 and c3's tree.
  assert.equal(git(objects, "cat-file", "-t", tag), "tag");
  assert.notEqual(tag, c3);
  assert.equal(
    git(objects, "rev-parse", `${tag}^{tree}`),
    git(up.bare, "rev-parse", `${c3}^{tree}`)
  );
  assert.equal(
    await trees.treeOf(ID, tag),
    null,
    "a base that names a tag's ID as its commit is not the commit's"
  );
  assert.equal(await trees.treeOf(ID, c3), git(up.bare, "rev-parse", `${c3}^{tree}`));
});

test("no token is written anywhere under the data root", () => {
  const hits = [];
  const walk = (dir) => {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      const file = path.join(dir, entry.name);
      if (entry.isDirectory()) walk(file);
      else if (entry.isFile() && fs.readFileSync(file).includes(TOKEN)) hits.push(file);
      else if (
        entry.isFile() &&
        fs.readFileSync(file).includes(Buffer.from(`x-access-token:${TOKEN}`).toString("base64"))
      )
        hits.push(file);
    }
  };
  walk(store.dataRoot);
  assert.deepEqual(hits, []);
});
