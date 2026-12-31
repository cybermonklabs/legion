import { type LazyExoticComponent, lazy } from "react";

type Tab = typeof import("../conversation/ConversationTab").ConversationTab;

let loading: Promise<Tab> | undefined;
let loaded: Tab | undefined;

function loadConversationTab(): Promise<Tab> {
  if (loading === undefined) {
    loading = import("../conversation/ConversationTab").then((module) => module.ConversationTab);
    loading.then(
      (tab) => {
        loaded = tab;
      },
      () => {
        loading = undefined;
      }
    );
  }
  return loading;
}

export const ConversationTab: LazyExoticComponent<Tab> = lazy(() => {
  const tab = loaded;
  if (tab === undefined) return loadConversationTab().then((module) => ({ default: module }));
  const answered = {
    // biome-ignore lint/suspicious/noThenProperty: a thenable is what `lazy` reads, and one that answers inside `then` draws a tab the first script already loaded in the same render.
    then: (onLoaded: (module: { default: Tab }) => void) => onLoaded({ default: tab }),
  };
  return answered as unknown as Promise<{ default: Tab }>;
});

const OPENS_CONVERSATION =
  /^\/issues\/[^/]+\/(?:conversation|comments\/[^/]+|messages\/[^/]+)\/?$/u;

export function startConversationTabAt(pathname: string, search: string): void {
  if (!OPENS_CONVERSATION.test(pathname)) return;
  const query = new URLSearchParams(search);
  if (query.get("issue_page") === "new" || query.get("conversation") === "tree") return;
  void loadConversationTab().catch(() => undefined);
}
