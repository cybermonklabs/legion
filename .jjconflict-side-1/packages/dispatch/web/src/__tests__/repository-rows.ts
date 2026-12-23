import { GITHUB_REPOSITORY_NAMES } from "@legion/contracts/github-repository-names";
import type { UserEvent } from "@testing-library/user-event";

const answers = new Map(GITHUB_REPOSITORY_NAMES.map((row) => [row.value, row.repository]));

/** Each row of the shared table (`GITHUB_REPOSITORY_NAMES`) as a box that trims what is typed
 *  reads it, as the server trims what it is sent: by the table's row for the trimmed value
 *  (`typed`); no row holds U+0085 or U+FEFF, the two characters the two trims treat apart.
 *  An emptied box clears the setting, which no rule judges, so its answer is
 *  `"clear"`. A row whose trimmed value the table holds no row for throws as this module loads. */
export const rowsAsTyped = GITHUB_REPOSITORY_NAMES.map(({ value }) => {
  const typed = value.trim();
  const repository = typed === "" ? ("clear" as const) : answers.get(typed);
  if (repository === undefined) {
    throw new Error(`the table holds no row for ${JSON.stringify(typed)}, the trim of a row`);
  }
  return { repository, typed, value };
});

/** Each row of the shared table with whether the server takes it: what a box held to the
 *  server's rule answers for the row as typed. */
export const serverTakes = GITHUB_REPOSITORY_NAMES.map(({ repository, value }) => ({
  value,
  takes: repository !== null,
}));

/** Whether `box` takes each row of the shared table, in the table's order: the box is cleared,
 *  the row pasted into it in one edit, as a person pastes a draft, and its validity read, which
 *  the browser checks against the value as typed. The empty row is the box cleared. */
export async function boxTakes(
  user: UserEvent,
  box: HTMLInputElement
): Promise<{ value: string; takes: boolean }[]> {
  const takes: { value: string; takes: boolean }[] = [];
  for (const { value } of GITHUB_REPOSITORY_NAMES) {
    await user.clear(box);
    await user.click(box);
    if (value !== "") await user.paste(value);
    takes.push({ value, takes: box.validity.valid });
  }
  return takes;
}
