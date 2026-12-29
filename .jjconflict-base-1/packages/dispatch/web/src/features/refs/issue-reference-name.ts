import { statusText } from "../project/board-model";

export function issueReferenceName(key: string, status: string, title: string): string {
  return `${key}, ${statusText(status)}, ${title}`;
}
