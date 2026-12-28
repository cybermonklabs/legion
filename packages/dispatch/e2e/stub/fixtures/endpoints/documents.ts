import { createHash } from "node:crypto";

import { answers, type Endpoint } from "../endpoint";
import { type Issue, type IssueDocument, issuesOf, type World } from "../world";
import { actor, documentApproval, tree } from "./threads";

type Held = Issue & { readonly project: string };

function reader(world: World) {
  return actor({ id: world.signedInAs.login, kind: "user" });
}

function version(world: World, held: IssueDocument) {
  return {
    authors: [reader(world)],
    created_at: world.at,
    named: false,
    number: 1,
    size: Buffer.byteLength(held.text),
    summary: null,
  };
}

function document(world: World, issue: Held, held: IssueDocument) {
  return {
    approval: documentApproval(world, issue.key),
    created_at: world.at,
    created_by: reader(world),
    id: held.id,
    issue_key: issue.key,
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: issue.project,
    ref_key: `${issue.key}/spec`,
    session_id: null,
    slug: "spec",
    versions: [version(world, held)],
  };
}

/** The issue whose document the artifact path names, with that document. */
function holderOf(world: World, path: string) {
  const id = path.split("/")[4];
  for (const issue of issuesOf(world)) {
    if (issue.document !== null && issue.document.id === id) return { held: issue.document, issue };
  }
  return undefined;
}

/** What a thread's reading pane reads of an approval's document: the document and its one
 *  version, made by the reader at the world's time. */
export const documentEndpoints: readonly Endpoint[] = [
  {
    answer: (world, ask) => {
      const found = holderOf(world, ask.path);
      return found === undefined
        ? answers({ error: "artifact not found" }, 404)
        : answers(document(world, found.issue, found.held));
    },
    method: "GET",
    path: "/api/v1/artifacts/{id}",
  },
  {
    answer: (world, ask) => {
      const found = holderOf(world, ask.path);
      if (found === undefined || ask.path.split("/")[6] !== "1") {
        return answers({ error: "version not found" }, 404);
      }
      const { text } = found.held;
      return answers({
        ...version(world, found.held),
        markdown: text,
        markdown_tree: tree(text),
        sha256: createHash("sha256").update(text).digest("hex"),
      });
    },
    method: "GET",
    path: "/api/v1/artifacts/{id}/versions/{number}",
  },
];
