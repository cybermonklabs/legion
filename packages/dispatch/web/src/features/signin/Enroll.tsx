import { Button } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useLayoutEffect, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { api } from "../../api/client";
import { heldPress } from "../../components/held-press";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { ShellMessagePage } from "../../message-pages";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { CeremonyAlert } from "./CeremonyAlert";
import { type CeremonyRefusal, ceremonyRefusal } from "./refusals";
import { passkeySignedIn } from "./signed-in";
import { makePasskey, passkeysSupported } from "./webauthn";

const LINK_READ = { enrollLinkRead: true } as const;
type Check = { email: string } | { refusal: CeremonyRefusal };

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
  // biome-ignore lint/correctness/useExhaustiveDependencies: `attempt` is the trigger: a Retry asks for the link's options again
  useEffect(() => {
    if (!supported || token === "") return;
    let here = true;
    setCheck(undefined);
    void api
      .passkeyEnrollmentOptions(token)
      .then(
        (options) => {
          if (here) setCheck({ email: options.email });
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
          Create a passkey for <strong>{check.email}</strong>.
        </p>
        {refusal?.retry === false ? null : (
          <div className="mt-8">
            <Button
              onClick={heldPress(creating, press).onClick}
              pending={creating}
              variant="primary"
            >
              {creating ? "Creating the passkey…" : "Create a passkey"}
            </Button>
          </div>
        )}
        {refusal === undefined ? null : (
          <CeremonyAlert refusal={refusal} onRetry={press} retrying={creating} />
        )}
      </>
    );
  };
  return <ShellMessagePage title="Enroll a passkey">{body()}</ShellMessagePage>;
}
