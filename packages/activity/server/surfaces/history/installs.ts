/**
 * Production deploys: the build of each program that runs Legion for real work, from Dispatch's
 * deploy records. The records hold each program's build now, not the builds before it and not
 * whether a daemon ran it.
 */
import { z } from "zod";
import type { DispatchGet } from "./collect";

/**
 * The programs that run Legion for real work, as Dispatch's deploy records name them. The sandbox
 * and smoke programs and Dispatch itself are not daemons that run real issues.
 */
export const productionPrograms: readonly string[] = [
  "legion-linux",
  "legion-aengenvs",
  "legion-ossv",
  "legion-bet",
  "legion-infra",
  "legion-vlx",
];

/** One program's deployed build now, from Dispatch's deploy records. */
export type Deploy = { program: string; commit: string; at: number; href: string };

const sha = /^[0-9a-f]{40}$/;

/** The change a done record names: a pull request or a release tag on GitHub; else null. */
export function changeOf(
  href: string
): { repository: string; pull: number } | { repository: string; tag: string } | null {
  const pull = href.match(/^https:\/\/github\.com\/([\w.-]+\/[\w.-]+)\/pull\/(\d+)\/?$/);
  if (pull?.[1] && pull[2]) return { repository: pull[1], pull: Number(pull[2]) };
  const tag = href.match(/^https:\/\/github\.com\/([\w.-]+\/[\w.-]+)\/releases\/tag\/([^/?#]+)$/);
  if (tag?.[1] && tag[2]) return { repository: tag[1], tag: decodeURIComponent(tag[2]) };
  return null;
}

const deployAnswer = z.object({
  deploys: z.array(
    z.object({
      program: z.string(),
      commit: z.string().regex(sha),
      deployed_at: z.iso.datetime({ offset: true }),
      url: z.string().nullish(),
    })
  ),
});

/** A commit's page on GitHub: the link of a deploy that has no link of its own to show. */
export const commitHref = (repository: string, commit: string) =>
  `https://github.com/${repository}/commit/${commit}`;

/** The deployed builds of a repository's production programs, from Dispatch. */
export async function readDeploys(
  dispatch: DispatchGet,
  repository: string,
  programs: readonly string[] = productionPrograms
): Promise<Deploy[]> {
  const answer = deployAnswer.safeParse(
    await dispatch(`/api/v1/deploys?${new URLSearchParams({ repo: repository })}`)
  );
  if (!answer.success) throw new Error(`Dispatch's deploy records of ${repository} did not parse`);
  return answer.data.deploys
    .filter((row) => programs.includes(row.program))
    .map((row) => ({
      program: row.program,
      commit: row.commit,
      at: Date.parse(row.deployed_at),
      // Each row needs a link: a deploy Dispatch records with none links to its commit.
      href: row.url || commitHref(repository, row.commit),
    }));
}
