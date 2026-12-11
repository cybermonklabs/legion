import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { linkText } from "../../theme/shell-classes";
import type { CeremonyRefusal } from "./refusals";

/** Groups the refusal, retry and sign-in link, in that order; each wraps within the message. */
export function CeremonyAlert({
  refusal,
  onRetry,
  retrying = false,
}: {
  refusal: CeremonyRefusal;
  onRetry?: () => void;
  retrying?: boolean;
}): ReactNode {
  return (
    <div className="mt-4 space-y-3">
      <QueryError message={refusal.message} />
      {refusal.retry && onRetry !== undefined ? (
        <button
          className={`text-sm underline ${linkText}`}
          {...heldPress(retrying, onRetry)}
          type="button"
        >
          Try again
        </button>
      ) : null}
      {refusal.signIn ? (
        <Link className={`block text-sm underline ${linkText}`} to="/">
          Sign in with a passkey
        </Link>
      ) : null}
    </div>
  );
}
