import type { PageOfProjectV2, ProjectV2 } from "@legion/contracts/dispatch-api-v2";

import { type PageRequest, wholeList } from "./whole-list";

const wholeProjectList = wholeList<PageOfProjectV2, ProjectV2>({
  keptChanging: "The projects kept changing while they were read. Try again.",
  keyOf: ({ key }) => key,
  limit: 200,
  rowsMove: "never",
  rowsOf: ({ items }) => items,
});

export async function everyProject(
  readPage: (page: PageRequest) => Promise<PageOfProjectV2>
): Promise<ProjectV2[]> {
  return (await wholeProjectList(readPage)).rows;
}
