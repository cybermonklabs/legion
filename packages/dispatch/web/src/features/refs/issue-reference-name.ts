import { statusText } from "../../lib/issue-status";

export function issueReferenceName(key: string, status: string, title: string): string {
  return `${key}, ${statusText(status)}, ${title}`;
}
