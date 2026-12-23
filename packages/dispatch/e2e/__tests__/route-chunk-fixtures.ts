import type { ManifestChunk } from "../../web/scripts/route-chunks";
import type { RouteEntry } from "../../web/src/route-data";

export function chunk(file: string, fields: Partial<ManifestChunk> = {}): ManifestChunk {
  return {
    dynamicImports: [],
    file,
    imports: [],
    isDynamicEntry: false,
    isEntry: false,
    src: null,
    ...fields,
  };
}

export function lookup<T>(table: Readonly<Record<string, T>>, what: string) {
  return (key: string): T => {
    const value = table[key];
    if (value === undefined) {
      throw new Error(`the code read the ${what} of ${key}, which the row gives none for`);
    }
    return value;
  };
}

export const ANSWERS: RouteEntry = {
  id: "answers",
  paths: ["/answers"],
  module: "features/answers/AnswersPage.tsx",
  component: "AnswersPage",
  load: "lazy",
};
export const INBOX: RouteEntry = {
  id: "inbox",
  paths: ["/", "/credentials/*"],
  module: "inbox-page.tsx",
  component: "InboxPage",
  load: "eager",
};
export const ISSUE: RouteEntry = {
  id: "issue",
  paths: ["/issues/:key/*"],
  module: "features/issue-page/IssuePage.tsx",
  component: "IssuePage",
  load: "lazy",
};

export const ANSWERS_SRC = "src/features/answers/AnswersPage.tsx";
export const WEB = "packages/dispatch/web/src";
