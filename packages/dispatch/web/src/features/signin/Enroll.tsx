import type { PasskeyEnrollmentOptions } from "@legion/contracts";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useLayoutEffect, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { api } from "../../api/client";
import { heldPress } from "../../components/held-press";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  primaryButtonBg,
  primaryButtonHoverBg,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { CeremonyAlert } from "./CeremonyAlert";
import { type CeremonyRefusal, ceremonyRefusal } from "./refusals";
import { ShellMessagePage } from "./ShellMessagePage";
import { passkeySignedIn } from "./signed-in";
import { makePasskey, passkeysSupported } from "./webauthn";

const LINK_READ = { enrollLinkRead: true } as const;
type Check = { options: PasskeyEnrollmentOptions } | { refusal: CeremonyRefusal };

/** Public enrollment: scrub the fragment before paint or a request, and keep it only in this mount. */
export function Enroll(): ReactNode {
  useDocumentTitle("Enroll a passkey · Dispatch");
  const location = useLocation();
  const navigate = useNavigate();
  const client = useQueryClient();
  const guard = useSubmitGuard();
  const [token, setToken] = useState(() => location.hash.slice(1));
  const [check, setCheck] = useState<Check>();
  const [attempt, setAttempt] = useState(0);
  const [creating, setCreating] = useState(false);
  const [refusal, setRefusal] = useState<CeremonyRefusal>();
  const supported = passkeysSupported();
  useLayoutEffect(() => {
    if (location.hash === "") return;
    // Scrub before paint, including before the router has subscribed to its history.
    window.history.replaceState(
      { ...window.history.state, usr: LINK_READ },
      "",
      `${location.pathname}${location.search}`
    );
  }, [location.hash, location.pathname, location.search]);
  useEffect(() => {
    if (location.hash === "") return;
    setToken(location.hash.slice(1));
    setCheck(undefined);
    setRefusal(undefined);
    navigate(
      { pathname: location.pathname, search: location.search, hash: "" },
      { replace: true, state: LINK_READ }
    );
  }, [location.hash, location.pathname, location.search, navigate]);
  useEffect(() => {
    if (!supported || token === "") return;
    let here = true;
    setCheck(undefined);
    void api
      .passkeyEnrollmentOptions(token)
      .then(
        (options) => {
          if (here) setCheck({ options });
        },
        (error: unknown) => {
          if (here) setCheck({ refusal: ceremonyRefusal(error, "create") });
        }
      )
      .finally(() => guard.release());
    return () => {
      here = false;
    };
  }, [token, supported, attempt, guard]);

  const enroll = async () => {
    setCreating(true);
    setRefusal(undefined);
    try {
      // Reading the page may take longer than a ceremony's five minutes. Every press begins anew.
      await api.passkeyEnroll(await makePasskey(await api.passkeyEnrollmentOptions(token)));
      await passkeySignedIn(client);
      navigate("/", { replace: true });
    } catch (error) {
      setRefusal(ceremonyRefusal(error, "create"));
    } finally {
      setCreating(false);
      guard.release();
    }
  };
  const press = () => {
    guard.guard(() => void enroll());
  };
  const retryCheck = () => {
    guard.guard(() => setAttempt((value) => value + 1));
  };
  const body = (): ReactNode => {
    if (!supported)
      return (
        <CeremonyAlert refusal={{ message: "This browser cannot make a passkey.", retry: false }} />
      );
    if (token === "")
      return (
        <CeremonyAlert
          refusal={{
            message:
              location.state?.enrollLinkRead === true
                ? "Open the link again from its message."
                : "This link is incomplete.",
            retry: false,
          }}
        />
      );
    if (check === undefined)
      return (
        <p className={`mt-3 ${textSecondaryOnSurface}`} role="status">
          Checking the link…
        </p>
      );
    if ("refusal" in check) return <CeremonyAlert refusal={check.refusal} onRetry={retryCheck} />;
    return (
      <>
        <p className={`mt-3 break-words ${textSecondaryOnSurface}`}>
          Create a passkey for <strong>{check.options.email}</strong>.
        </p>
        {refusal?.retry === false ? null : (
          <button
            className={`mt-8 rounded-lg px-4 py-2 font-semibold ${primaryButtonBg} ${primaryButtonHoverBg}`}
            {...heldPress(creating, press)}
            type="button"
          >
            {creating ? "Creating the passkey…" : "Create a passkey"}
          </button>
        )}
        {refusal === undefined ? null : (
          <CeremonyAlert refusal={refusal} onRetry={press} retrying={creating} />
        )}
      </>
    );
  };
  return <ShellMessagePage title="Enroll a passkey">{body()}</ShellMessagePage>;
}
