import type { Issue, NewIssueSettings } from "@legion/contracts";
import { api, type WriteMethod } from "../../api/client";
import type { Attempt } from "../writes/keyed-write";
import type { Writes } from "../writes/write-store";
import { press, type UnconfirmedWrite, unconfirmedWrite } from "./offer";

function firstCriterion(words: string): string {
  return `:::check{}\n${words}\n:::\n`;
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
  const issue = await press(writes, `New issue “${words}”`, "POST", (bounds) =>
    api.createIssue(
      { project, title: words, ...(settings.label === "" ? {} : { labels: [settings.label] }) },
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
  const what = `its route to the session ${settings.session}`;
  let routed: Issue | null;
  try {
    routed = await press(writes, `${issue.key} to ${settings.session}`, "PATCH", (bounds) =>
      api.patchIssue(issue.key, { search_route: settings.session }, bounds)
    );
  } catch (error) {
    return filed({ ...unconfirmedWrite(error, "the write did not reach Dispatch."), what });
  }
  if (routed?.route !== target) {
    return filed({ kind: "refused", refusal: "Dispatch left the issue route unchanged.", what });
  }
  if (!firstMessage) {
    return filed();
  }
  try {
    const message = await press(writes, `The first message on ${issue.key}`, "POST", (bounds) =>
      api.createSearchIntakeMessage(issue.key, { body: words, session: settings.session }, bounds)
    );
    return message?.deliveries?.at(-1)?.state === "failed"
      ? { firstMessage, issue, session: "" }
      : filed();
  } catch (error) {
    return filed({
      ...unconfirmedWrite(error, "the write did not reach Dispatch."),
      what: "its first message",
    });
  }
}
