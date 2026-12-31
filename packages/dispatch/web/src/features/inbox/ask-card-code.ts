import { useEffect, useSyncExternalStore } from "react";

import {
  type AskCardCode,
  type AskCardComponent,
  askCardNow,
  heardAskCard,
  provideAskCard,
  setAskCardWait,
} from "./ask-card-store";

let loading: Promise<AskCardComponent> | undefined;

export function loadAskCard(): Promise<AskCardComponent> {
  const now = askCardNow();
  if (typeof now !== "string") return Promise.resolve(now);
  if (loading === undefined) {
    const attempt = import("./AskCard").then((module) => {
      provideAskCard(module.AskCard);
      return module.AskCard;
    });
    loading = attempt;
    attempt.catch(() => {
      if (loading !== attempt) return;
      loading = undefined;
      setAskCardWait("failed");
    });
    if (now === "failed") setAskCardWait("retrying");
  }
  return loading;
}

export function retryAskCard(): void {
  void loadAskCard().catch(() => undefined);
}

export function useAskCardCode(wanted = true): AskCardCode {
  const code = useSyncExternalStore(heardAskCard, askCardNow, askCardNow);
  useEffect(() => {
    if (wanted && code === "loading") retryAskCard();
  }, [code, wanted]);
  return code;
}

export function askCardWaits(code: AskCardCode): code is "loading" {
  return code === "loading";
}

export function askCardFailed(code: AskCardCode): code is "failed" | "retrying" {
  return code === "failed" || code === "retrying";
}

const ROUTES_WITH_CARDS: ReadonlySet<string> = new Set(["issue", "project-document"]);

export function startAskCardFor(routeId: string | undefined): void {
  if (routeId !== undefined && ROUTES_WITH_CARDS.has(routeId)) retryAskCard();
}
