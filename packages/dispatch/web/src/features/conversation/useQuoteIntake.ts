import type { MutationKey } from "@tanstack/react-query";
import { useCallback, useEffect, useEffectEvent, useMemo, useState } from "react";

import { useSending } from "../../hooks/useSending";
import { quoteWaiting, useQuoteWake } from "../threads/quote-reply";
import { issueComposerKey, issueDocumentCommentKey } from "./composer-model";
import { composerNameOf } from "./composer-names";
import { useHeldSends } from "./held-sends";
import { useUnsentDrafts } from "./unsent-drafts";

export interface IssueDocumentQuote {
  readonly active: boolean;
  readonly end: () => void;
  readonly key: MutationKey;
}

export function useIssueDocumentQuote(
  issueKey: string,
  outline: boolean,
  open?: () => boolean
): IssueDocumentQuote {
  const sendKey = useMemo(() => issueComposerKey(issueKey, outline), [issueKey, outline]);
  const key = useMemo(() => issueDocumentCommentKey(issueKey, outline), [issueKey, outline]);
  const name = composerNameOf(key);
  const store = useHeldSends();
  const unsent = useUnsentDrafts();
  const [composing, setComposing] = useState(() =>
    store.get(key) !== undefined || unsent.readAway(name, null) !== undefined ? name : undefined
  );
  const active = composing === name;
  const { sending, sendingNow } = useSending(sendKey);
  useQuoteWake(name);
  const start = useEffectEvent(() => {
    if (active || !quoteWaiting(name) || sending || sendingNow() || store.sendingNow(sendKey))
      return;
    if (open?.() !== false) setComposing(name);
  });
  useEffect(() => {
    start();
  });
  const end = useCallback(() => setComposing(undefined), []);
  return useMemo(() => ({ active, end, key }), [active, end, key]);
}
