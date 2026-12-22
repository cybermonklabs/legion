import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useId, useMemo, useState } from "react";
import { ApiError, api, apiErrorMessage } from "../../api/client";
import { CopyButton } from "../../components/CopyButton";
import { heldField } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { secondaryButtonCompact } from "../../theme/shell-classes";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { settingsFieldLabel, settingsMonoInput } from "./classes";

/** Groups the email input with Create, and the result with its expiry, Copy, and Close. */
export function PasskeyLinkForm(): ReactNode {
  const queryClient = useQueryClient();
  const id = useId();
  const mutationKey = useMemo(() => ["member-passkey-link", id], [id]);
  const guard = useSubmitGuard();
  const [email, setEmail] = useState("");
  const address = email.trim().toLowerCase();
  const link = useKeyedWrite({
    gcTime: 0,
    inline: true,
    mutationKey,
    label: (recipient: string) => `Passkey link for ${recipient}`,
    method: "POST",
    write: (recipient, bounds) => api.createPasskeyLink(recipient, bounds),
    onSettled: () => guard.release(),
  });
  const { reset, forgetUnanswered } = link;
  const close = useCallback(() => {
    reset();
    forgetUnanswered();
    // An answer that arrives after this form unmounts must not leave a link in the mutation cache.
    const cache = queryClient.getMutationCache();
    for (const mutation of cache.findAll({ exact: true, mutationKey })) cache.remove(mutation);
  }, [forgetUnanswered, mutationKey, queryClient, reset]);
  useEffect(() => close, [close]);
  return (
    <>
      <form
        className="mt-4 flex flex-wrap items-end gap-3"
        onSubmit={(event) => {
          event.preventDefault();
          if (link.isPending || address === "") return;
          guard.guard(() => {
            close();
            link.mutate(address);
          });
        }}
      >
        <label className={`min-w-0 flex-1 basis-48 ${settingsFieldLabel}`}>
          Invited email
          <input
            className={settingsMonoInput}
            onChange={(event) => setEmail(event.target.value)}
            type="email"
            value={email}
            {...heldField(link.isPending)}
          />
        </label>
        <button
          className={secondaryButtonCompact}
          aria-disabled={link.isPending || address === "" || undefined}
          type="submit"
        >
          Create Passkey Link
        </button>
      </form>
      {link.unanswered !== undefined ? (
        <p className="mt-4 text-sm" role="status">
          The server made the link but did not return it. Create a new link to replace it.
        </p>
      ) : link.isError ? (
        <QueryError
          message={
            stoppedNote(link, "the passkey link", "created") ??
            (link.error instanceof ApiError && link.error.code === "RESTRICTED_MEMBER_UNAVAILABLE"
              ? "Passkey links are not available until restricted member enrollment is enabled."
              : apiErrorMessage(link.error, "Could not make the passkey link."))
          }
        />
      ) : null}
      {link.data == null ? null : (
        <div className="mt-4 min-w-0 space-y-3 [overflow-wrap:anywhere]" role="status">
          <p>Passkey link for {link.variables}</p>
          <code className="block min-w-0 select-text">{link.data.link}</code>
          <p>
            Expires{" "}
            <time dateTime={link.data.expires_at}>
              {new Date(link.data.expires_at).toLocaleString()}
            </time>
          </p>
          <div className="flex flex-wrap items-center gap-3">
            <CopyButton
              key={link.data.link}
              label="Copy"
              value={link.data.link}
              what="passkey link"
            >
              Copy
            </CopyButton>
            <button className={secondaryButtonCompact} onClick={close} type="button">
              Close
            </button>
          </div>
        </div>
      )}
    </>
  );
}
