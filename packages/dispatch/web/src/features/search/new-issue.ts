import { api, type WriteMethod } from "../../api/client";
import type { Issue, NewIssueSettings } from "../../api/types";
import type { Attempt, Writes } from "../writes/write-store";
import { press, type UnconfirmedWrite, unconfirmedWrite } from "./offer";

function firstCriterion(words: string): string {
  return `:::check{}\n${words}\n:::\n`;
}

function titleAndSpec(words: string): { readonly spec: string; readonly title: string } {
  const [title = "", ...rest] = words.trim().split(/\r?\n/u);
  return { spec: rest.join("\n").trim(), title: title.trim() };
}

export interface NewIssueWrite {
  readonly firstMessage: boolean;
  readonly project: string;
  readonly settings: NewIssueSettings;
  readonly words: string;
}

export type RefusedWrite = UnconfirmedWrite & { readonly what: string };

export interface FiledIssue {
  readonly firstMessage: boolean;
  readonly issue: Issue;
  readonly session: string;
  readonly refused?: RefusedWrite;
}

async function writeOnto<T>(
  writes: Writes,
  what: string,
  label: string,
  method: WriteMethod,
  write: Attempt<T>
): Promise<RefusedWrite | undefined> {
  try {
    await press(writes, label, method, write);
    return undefined;
  } catch (error) {
    return { ...unconfirmedWrite(error, "the write did not reach Dispatch."), what };
  }
}

export async function fileNewIssue(
  writes: Writes,
  { firstMessage, project, settings, words }: NewIssueWrite
): Promise<FiledIssue | undefined> {
  const { spec, title } = titleAndSpec(words);
  const issue = await press(writes, `New issue “${title}”`, "POST", (bounds) =>
    api.createIssue(
      {
        project,
        title,
        ...(spec === "" ? {} : { spec }),
        ...(settings.label === "" ? {} : { labels: [settings.label] }),
      },
      bounds
    )
  );
  if (issue === null) {
    return undefined;
  }
  const filed = (refused?: RefusedWrite): FiledIssue => ({
    firstMessage,
    issue,
    refused,
    session: settings.session,
  });
  const criterion = await writeOnto(
    writes,
    "its first criterion",
    `The first criterion of ${issue.key}`,
    "POST",
    (bounds) =>
      api.uploadArtifact(
        { issue: issue.key },
        { content: firstCriterion(words), name: "verification.md" },
        bounds
      )
  );
  if (criterion !== undefined || settings.session === "") {
    return filed(criterion);
  }
  const target = `session:${settings.session}`;
  const route = await writeOnto(
    writes,
    `its route to the session ${settings.session}`,
    `${issue.key} to ${settings.session}`,
    "PATCH",
    (bounds) => api.patchIssue(issue.key, { route: target }, bounds)
  );
  if (route !== undefined || !firstMessage) {
    return filed(route);
  }
  return filed(
    await writeOnto(
      writes,
      "its first message",
      `The first message on ${issue.key}`,
      "POST",
      (bounds) => api.createMessage(issue.key, { body: words, delivery: "aside", target }, bounds)
    )
  );
}
