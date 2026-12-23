import { GITHUB_REPOSITORY_NAMES } from "@legion/contracts/github-repository-names";
import type { UserEvent } from "@testing-library/user-event";

const answers = new Map(GITHUB_REPOSITORY_NAMES.map((row) => [row.value, row.repository]));

export const rowsAsTyped = GITHUB_REPOSITORY_NAMES.map(({ value }) => {
  const typed = value.trim();
  const repository = typed === "" ? ("clear" as const) : answers.get(typed);
  if (repository === undefined) {
    throw new Error(`the table holds no row for ${JSON.stringify(typed)}, the trim of a row`);
  }
  return { repository, typed, value };
});

export const serverTakes = GITHUB_REPOSITORY_NAMES.map(({ repository, value }) => ({
  value,
  takes: repository !== null,
}));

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
