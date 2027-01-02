import { randomUUID } from "node:crypto";
import { STATUS_CODES } from "node:http";
import type { FolderV2 } from "@legion/contracts/dispatch-api-v2";
import type { Result } from "../../../web/src/api/paths";
import {
  type Answer,
  answers,
  type Endpoint,
  jsonBody,
  named,
  UnmodelledRequest,
} from "../endpoint";
import { foldersOf, isIssueClosed, scenarioIssue, signedIn } from "../issue-state";
import { type Issue, issuesOf, type World } from "../world";

export interface FiledRow {
  readonly id: string;
  readonly name: string;
  readonly ref_key: string;
  readonly slug: string;
}

type DocumentsOf = (world: World, issue: Issue) => readonly FiledRow[];

const PROBLEM_TYPE_BASE = "https://cybermonklabs.github.io/legion/dispatch/reference/problems/";

function refusal(code: string, error: string, status: number): Answer {
  return {
    body: {
      code,
      detail: error,
      error,
      status,
      title: STATUS_CODES[status] ?? "",
      type: `${PROBLEM_TYPE_BASE}#${code.toLowerCase()}`,
    },
    headers: { "content-type": "application/problem+json" },
    status,
  };
}

const NAME_LIMIT = 200;
const DEPTH_LIMIT = 8;
const ADDRESS_LIMIT = 1024;

const issueMissing = () => refusal("ISSUE_NOT_FOUND", "issue not found", 404);
const folderMissing = () =>
  refusal(
    "FOLDER_NOT_FOUND",
    "No live folder of the issue has the id: a folder of another issue, a deleted one and one the caller may not see read alike.",
    404
  );
const issueClosed = (key: string) =>
  refusal("ISSUE_CLOSED", `${key} is closed; reopen it to change its folders`, 409);
const tooDeep = () =>
  refusal(
    "FOLDER_TOO_DEEP",
    `The write would put a folder more than ${DEPTH_LIMIT} levels below the top of the list.`,
    409
  );

function onlyFields(input: Record<string, unknown>, known: readonly string[]): void {
  const others = Object.keys(input).filter((name) => !known.includes(name));
  if (others.length > 0)
    throw new UnmodelledRequest(`unmodelled field: ${others.sort().join(", ")}`);
}

function trimmed(value: string): string {
  return value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
}

function nameRefusal(name: string): Answer | undefined {
  if (name === "") return refusal("INVALID_FOLDER", "A folder name must not be empty.", 400);
  if ([...name].length > NAME_LIMIT) {
    return refusal("INVALID_FOLDER", `A folder name holds at most ${NAME_LIMIT} characters.`, 400);
  }
  if (/\p{Cc}/u.test(name)) {
    return refusal("INVALID_FOLDER", "A folder name holds no control character.", 400);
  }
  return undefined;
}

function parentOf(input: Record<string, unknown>): string | null | undefined {
  const value = input.parent_id;
  if (value === undefined || value === null) return value;
  if (typeof value !== "string") throw new UnmodelledRequest("expected parent_id as a string");
  return value;
}

function level(folders: readonly FolderV2[], id: string | null): number {
  let depth = 0;
  for (let at = id; at !== null; depth += 1) {
    at = folders.find((folder) => folder.id === at)?.parent_id ?? null;
  }
  return depth;
}

function height(folders: readonly FolderV2[], id: string): number {
  const below = folders.filter((folder) => folder.parent_id === id);
  return 1 + Math.max(0, ...below.map((folder) => height(folders, folder.id)));
}

function within(folders: readonly FolderV2[], id: string, ancestor: string): boolean {
  for (let at: string | null = id; at !== null; ) {
    if (at === ancestor) return true;
    at = folders.find((folder) => folder.id === at)?.parent_id ?? null;
  }
  return false;
}

function heldFolder(world: World, id: string | undefined) {
  for (const issue of issuesOf(world)) {
    const folders = foldersOf(world, issue);
    const index = folders.findIndex((folder) => folder.id === id);
    if (index >= 0) return { folders, index, issue };
  }
  return undefined;
}

export function folderEndpoints(documentsOf: DocumentsOf): readonly Endpoint[] {
  const list: Endpoint = {
    answer: (world, ask) => {
      const key = ask.query.get("issue") ?? "";
      const issue = scenarioIssue(world, key);
      if (issue === undefined) return issueMissing();
      const limit = Number(ask.query.get("limit") ?? "200");
      const offset = Number(ask.query.get("offset") ?? "0");
      if (
        !Number.isSafeInteger(limit) ||
        !Number.isSafeInteger(offset) ||
        limit < 1 ||
        offset < 0
      ) {
        throw new UnmodelledRequest("expected whole limit and offset");
      }
      const folders = foldersOf(world, issue);
      return answers({
        items: folders.slice(offset, offset + limit),
        limit,
        offset,
        total: folders.length,
      } satisfies Result<"/api/v2/folders", "get">);
    },
    method: "GET",
    path: "/api/v2/folders",
    queries: ["issue", "limit", "offset"],
  };

  const create: Endpoint = {
    answer: (world, ask) => {
      const input = jsonBody(ask);
      onlyFields(input, ["actor", "issue", "name", "parent_id"]);
      if (input.actor !== undefined && input.actor !== null) {
        throw new UnmodelledRequest("the fake writes as the signed-in person");
      }
      if (typeof input.issue !== "string" || typeof input.name !== "string") {
        throw new UnmodelledRequest("expected issue and name as strings");
      }
      const issue = scenarioIssue(world, input.issue);
      if (issue === undefined) return issueMissing();
      if (isIssueClosed(world, issue.key)) return issueClosed(issue.key);
      const name = trimmed(input.name);
      const refused = nameRefusal(name);
      if (refused !== undefined) return refused;
      const folders = foldersOf(world, issue);
      const parent = parentOf(input) ?? null;
      if (parent !== null && !folders.some((folder) => folder.id === parent))
        return folderMissing();
      if (level(folders, parent) + 1 > DEPTH_LIMIT) return tooDeep();
      const made: FolderV2 = {
        created_at: new Date().toISOString(),
        created_by: signedIn(world),
        documents: [],
        id: randomUUID(),
        issue_key: issue.key,
        name,
        parent_id: parent,
        project: issue.project,
      };
      folders.push(made);
      return answers(made satisfies Result<"/api/v2/folders", "post">, 201);
    },
    method: "POST",
    path: "/api/v2/folders",
  };

  const change: Endpoint = {
    answer: (world, ask) => {
      const input = jsonBody(ask);
      onlyFields(input, ["name", "parent_id"]);
      const held = heldFolder(world, named(change, ask).id);
      if (held === undefined) return folderMissing();
      const { folders, index, issue } = held;
      if (isIssueClosed(world, issue.key)) return issueClosed(issue.key);
      const folder = folders[index] as FolderV2;
      let next = folder;
      if (input.name !== undefined) {
        if (typeof input.name !== "string")
          throw new UnmodelledRequest("expected name as a string");
        const name = trimmed(input.name);
        const refused = nameRefusal(name);
        if (refused !== undefined) return refused;
        next = { ...next, name };
      }
      const parent = parentOf(input);
      if (parent !== undefined && parent !== folder.parent_id) {
        if (parent !== null && !folders.some((each) => each.id === parent)) return folderMissing();
        if (parent !== null && within(folders, parent, folder.id)) {
          return refusal(
            "FOLDER_CYCLE",
            "The write would file a folder in itself or in a folder inside it.",
            409
          );
        }
        if (level(folders, parent) + height(folders, folder.id) > DEPTH_LIMIT) return tooDeep();
        next = { ...next, parent_id: parent };
      }
      folders[index] = next;
      return answers(next satisfies Result<"/api/v2/folders/{id}", "patch">);
    },
    method: "PATCH",
    path: "/api/v2/folders/{id}",
  };

  const remove: Endpoint = {
    answer: (world, ask) => {
      const held = heldFolder(world, named(remove, ask).id);
      if (held === undefined) return folderMissing();
      const { folders, index, issue } = held;
      if (isIssueClosed(world, issue.key)) return issueClosed(issue.key);
      const folder = folders[index] as FolderV2;
      folders.splice(index, 1);
      const movedFolders: string[] = [];
      folders.forEach((each, at) => {
        if (each.parent_id !== folder.id) return;
        movedFolders.push(each.id);
        folders[at] = { ...each, parent_id: folder.parent_id };
      });
      const parentAt = folders.findIndex((each) => each.id === folder.parent_id);
      const parent = folders[parentAt];
      if (parent !== undefined) {
        folders[parentAt] = { ...parent, documents: [...parent.documents, ...folder.documents] };
      }
      return answers({
        folder,
        moved_documents: [...folder.documents],
        moved_folders: movedFolders,
        parent_id: folder.parent_id,
      } satisfies Result<"/api/v2/folders/{id}", "delete">);
    },
    method: "DELETE",
    path: "/api/v2/folders/{id}",
  };

  const place: Endpoint = {
    answer: (world, ask) => {
      const input = jsonBody(ask);
      onlyFields(input, ["folder_id"]);
      const target = input.folder_id ?? null;
      if (target !== null && typeof target !== "string") {
        throw new UnmodelledRequest("expected folder_id as a string or null");
      }
      const id = named(place, ask).id;
      const issue = issuesOf(world).find((each) =>
        documentsOf(world, each).some((row) => row.id === id)
      );
      const row =
        issue === undefined ? undefined : documentsOf(world, issue).find((each) => each.id === id);
      if (issue === undefined || row === undefined) {
        return refusal("ARTIFACT_NOT_FOUND", "artifact not found", 404);
      }
      if (isIssueClosed(world, issue.key)) return issueClosed(issue.key);
      const folders = foldersOf(world, issue);
      if (target !== null && !folders.some((folder) => folder.id === target))
        return folderMissing();
      const bytes = Buffer.byteLength(row.ref_key);
      if (target !== null && bytes > ADDRESS_LIMIT) {
        return refusal(
          "INVALID_FOLDER",
          `The document ${row.name} has an address of ${bytes} bytes, past the graph's bound of ${ADDRESS_LIMIT} bytes, so it stays where it is.`,
          400
        );
      }
      folders.forEach((folder, at) => {
        const documents = folder.documents.filter((each) => each !== id);
        folders[at] = {
          ...folder,
          documents: folder.id === target ? [...documents, id] : documents,
        };
      });
      return answers({
        artifact_id: id,
        folder_id: target,
        issue_key: issue.key,
      } satisfies Result<"/api/v2/artifacts/{id}/folder", "put">);
    },
    method: "PUT",
    path: "/api/v2/artifacts/{id}/folder",
  };

  return [list, create, change, remove, place];
}
