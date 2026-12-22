import { api } from "../../api/client";
import type { Issue, NewIssueSettings } from "../../api/types";
import type { Writes } from "../writes/write-store";
import { press, type UnconfirmedWrite, unconfirmedWrite } from "./offer";

/** The criterion leaves the choice of surface, command and control to the issue's owner. */
export function firstCriterion(words: string): string {
  return `:::check{}\n${words}\n:::\n`;
}

/** What one acceptance of the offer writes. */
export interface NewIssueWrite {
  /** The project of the page the bar was opened on. */
  readonly project: string;
  /** The optional label configured for new issues from the search bar. */
  readonly settings: Pick<NewIssueSettings, "label">;
  /** The words the person typed, as they typed them. */
  readonly words: string;
}

/** What one acceptance made. */
export interface FiledIssue {
  readonly issue: Issue;
  /** Whether the separate verification document write was refused or stopped. */
  readonly refused?: UnconfirmedWrite;
}

// Save the person's words in the create, before the separate verification write.
// Once the issue exists, report a refusal against it instead of inviting a second create.
export async function fileNewIssue(
  writes: Writes,
  { project, settings, words }: NewIssueWrite
): Promise<FiledIssue | undefined> {
  const issue = await press(writes, `New issue “${words}”`, "POST", (bounds) =>
    api.createIssue(
      {
        project,
        title: words,
        spec: words,
        ...(settings.label === "" ? {} : { labels: [settings.label] }),
      },
      bounds
    )
  );
  if (issue === null) {
    return undefined;
  }
  try {
    await press(writes, `The first criterion of ${issue.key}`, "POST", (bounds) =>
      api.uploadArtifact(
        { issue: issue.key },
        { content: firstCriterion(words), name: "verification.md" },
        bounds
      )
    );
    return { issue };
  } catch (error) {
    return { issue, refused: unconfirmedWrite(error, "the write did not reach Dispatch.") };
  }
}
