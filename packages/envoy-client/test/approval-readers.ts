// What the approval reader inventory's client tests share. `captured` reads the answers
// Dispatch's own routes gave (`packages/contracts/fixtures/approval-readers`, which
// `TestTheApprovalReaderFixturesAreThisBuildsAnswers` in `packages/envoy/internal/dispatch/api`
// captures), and `ADDED` is the members a later Dispatch may add that a test lays over them.
import { readFileSync } from "node:fs";

type Json = Record<string, unknown>;

/** One captured fixture's answers, by scenario. */
export function captured(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(
      new URL(`../../contracts/fixtures/approval-readers/${name}`, import.meta.url),
      "utf8"
    )
  ) as Record<string, unknown>;
}

/** Members a later Dispatch may add to an approval or a review: the source version of a carried
 *  approval, the verdict on the latest version, and one no release names. */
export const ADDED = {
  carried_from_version: 1,
  current_sha256: "a".repeat(64),
  digest_owed: false,
  a_member_no_release_names: { nested: [1, "two", null] },
};

export function withAddedApproval(body: Json): Json {
  const { approval } = body;
  return {
    ...body,
    another_member_no_release_names: true,
    approval: { ...(approval as Json), ...ADDED },
  };
}
