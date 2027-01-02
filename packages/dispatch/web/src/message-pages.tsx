import { Button, ButtonLink } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId } from "react";
import { useLocation } from "react-router-dom";

import { firstFocusableIn } from "./components/focus-place";
import { RETRYING } from "./components/QueryError";
import { inboxSignInAddress } from "./features/inbox/entry-state";
import { useDocumentTitle } from "./features/shell/useDocumentTitle";
import { KeptWrites } from "./features/writes/KeptWrites";
import { writesOf } from "./features/writes/useWrites";
import { type ButtonRead, useReadButton } from "./hooks/read-button";
import { addressPath, copyAddress } from "./lib/page-address";
import {
  canvasText,
  card,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "./theme/shell-classes";

export function ShellMessagePage({
  children,
  title,
}: {
  children?: ReactNode;
  title: string;
}): ReactNode {
  useDocumentTitle("Dispatch");
  return (
    <main className={`grid min-h-dvh place-items-center px-6 ${canvasText}`}>
      <section className={`w-full max-w-md rounded-lg border p-8 ${card}`}>
        <p className={`text-xs font-medium ${textMutedOnSurface}`}>Dispatch</p>
        <h1 className="mt-2 text-xl font-semibold">{title}</h1>
        {children}
      </section>
    </main>
  );
}

export function SignInPage(): ReactNode {
  const notKeptWordsId = useId();
  const queryClient = useQueryClient();
  const { pathname, search, state } = useLocation();
  const query = copyAddress();
  query.set("next", inboxSignInAddress(pathname, search, state));
  return (
    <ShellMessagePage title="Make the next decision clear.">
      <p className={`mt-2 text-sm ${textSecondaryOnSurface}`}>
        Sign in to review your team&apos;s open decisions.
      </p>
      <div className="mt-6 flex">
        <ButtonLink
          aria-describedby={notKeptWordsId}
          href={addressPath("/auth/start", query)}
          onClick={(event) => {
            if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
            writesOf(queryClient).leavingToSignIn();
          }}
          variant="primary"
        >
          Sign in with Google
        </ButtonLink>
      </div>
      <KeptWrites notKeptWordsId={notKeptWordsId} />
    </ShellMessagePage>
  );
}

export function ConnectionErrorPage({
  onRetry,
  read,
}: {
  onRetry: () => void;
  read: ButtonRead;
}): ReactNode {
  const retry = useReadButton({
    landing: () => {
      const page = document.querySelector("main");
      return page === null ? undefined : firstFocusableIn(page, () => true);
    },
    reads: [read],
    start: onRetry,
    words: { busy: RETRYING, idle: "Retry" },
  });
  return (
    <ShellMessagePage title="Couldn't reach Dispatch.">
      <div className="mt-4 flex" role="alert">
        <Button {...retry.props} pending={retry.out} variant="link">
          {retry.label}
        </Button>
      </div>
    </ShellMessagePage>
  );
}
