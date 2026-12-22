import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { api } from "../../api/client";
import { heldPress } from "../../components/held-press";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { secondaryButton } from "../../theme/shell-classes";
import { CeremonyAlert } from "./CeremonyAlert";
import { type CeremonyRefusal, ceremonyRefusal } from "./refusals";
import { passkeySignedIn } from "./signed-in";
import { passkeysSupported, signWithPasskey } from "./webauthn";

/** The secondary sign-in action; AuthGate alone opens the shell after a fresh identity read. */
export function PasskeySignIn(): ReactNode {
  const client = useQueryClient();
  const guard = useSubmitGuard();
  const [pending, setPending] = useState(false);
  const [refusal, setRefusal] = useState<CeremonyRefusal>();
  const signIn = async () => {
    setRefusal(undefined);
    if (!passkeysSupported()) {
      setRefusal({ message: "This browser cannot use a passkey.", retry: false });
      guard.release();
      return;
    }
    setPending(true);
    try {
      await api.passkeySignIn(await signWithPasskey(await api.passkeySignInOptions()));
      await passkeySignedIn(client);
    } catch (error) {
      if (!(error instanceof Error && error.name === "NotAllowedError")) {
        setRefusal(ceremonyRefusal(error, "get"));
      }
    } finally {
      setPending(false);
      guard.release();
    }
  };
  const press = () => {
    guard.guard(() => void signIn());
  };
  return (
    <div>
      <button className={secondaryButton} {...heldPress(pending, press)} type="button">
        {pending ? "Signing in…" : "Sign in with a passkey"}
      </button>
      {refusal === undefined ? null : (
        <CeremonyAlert refusal={refusal} onRetry={press} retrying={pending} />
      )}
    </div>
  );
}
