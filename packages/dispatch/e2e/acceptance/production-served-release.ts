import { spawnSync } from "node:child_process";
import {
  matches,
  record,
  releaseCommitPattern,
  requireEvidence,
  UnknownEvidence,
  withoutReadCredentials,
} from "./production-read-receipt";

const s2PullRequest = "14311";

export function verifyServedRelease(
  deployment: Record<string, unknown>,
  env: NodeJS.ProcessEnv,
  checkout: string
): void {
  const { releases } = deployment;
  requireEvidence(
    record(releases) && record(releases.s2) && record(releases.served),
    "the deployment lacks its S2 and served release inputs"
  );
  const { mergeCommit } = releases.s2;
  const { commit } = releases.served;
  requireEvidence(
    matches(mergeCommit, releaseCommitPattern),
    "the S2 merge commit is missing or invalid"
  );
  requireEvidence(
    matches(commit, releaseCommitPattern),
    "the selected release commit is missing or invalid"
  );
  const ancestry = spawnSync(
    "git",
    ["--no-replace-objects", "merge-base", "--is-ancestor", mergeCommit, commit],
    { cwd: checkout, env: withoutReadCredentials(env), stdio: "ignore", timeout: 15_000 }
  );
  requireEvidence(
    ancestry.status === 0 || ancestry.status === 1,
    "cannot verify S2 merge ancestry in this checkout"
  );
  requireEvidence(ancestry.status === 0, "the selected release does not contain the S2 merge");
  const lookup = spawnSync(
    "gh",
    ["pr", "view", s2PullRequest, "--repo", "cybermonklabs/legion", "--json", "state,mergeCommit"],
    {
      cwd: checkout,
      env: withoutReadCredentials(env),
      encoding: "utf8",
      timeout: 15_000,
      maxBuffer: 16_384,
    }
  );
  requireEvidence(lookup.status === 0, "cannot read the S2 pull request merge record");
  let merge: unknown;
  try {
    merge = JSON.parse(lookup.stdout);
  } catch {
    throw new UnknownEvidence("the S2 pull request merge record is invalid");
  }
  requireEvidence(
    record(merge) &&
      merge.state === "MERGED" &&
      record(merge.mergeCommit) &&
      matches(merge.mergeCommit.oid, releaseCommitPattern) &&
      merge.mergeCommit.oid === env.DISPATCH_CHECK_S2_MERGE_COMMIT &&
      merge.mergeCommit.oid === releases.s2.mergeCommit,
    "the recorded S2 merge does not match the merged pull request"
  );
  const s2 = releases.s2;
  requireEvidence(
    record(releases.s1) &&
      releases.s1.tag === env.DISPATCH_CHECK_S1_TAG &&
      releases.s1.digest === env.DISPATCH_CHECK_S1_DIGEST,
    "the recorded S1 release does not match the selected release inputs"
  );
  requireEvidence(
    matches(env.DISPATCH_CHECK_S2_COMMIT, releaseCommitPattern) &&
      env.DISPATCH_CHECK_S2_COMMIT === s2.commit &&
      env.DISPATCH_CHECK_S2_TAG === s2.tag &&
      matches(env.DISPATCH_CHECK_S2_DIGEST, /^sha256:[0-9a-f]{64}$/u) &&
      env.DISPATCH_CHECK_S2_DIGEST === s2.digest,
    "the recorded S2 release does not match the selected release inputs"
  );
  const served = releases.served;
  const selected =
    served.commit === s2.commit
      ? { commit: s2.commit, digest: s2.digest }
      : { commit: env.DISPATCH_CHECK_SERVED_COMMIT, digest: env.DISPATCH_CHECK_SERVED_DIGEST };
  requireEvidence(
    matches(selected.commit, releaseCommitPattern) &&
      matches(selected.digest, /^sha256:[0-9a-f]{64}$/u) &&
      served.commit === selected.commit &&
      served.digest === selected.digest,
    "the recorded served release does not match the selected release inputs"
  );
}
