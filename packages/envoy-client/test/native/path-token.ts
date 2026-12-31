import { newDpopKey } from "@legion/cipher-client/dpop";
import type { NativePathCapabilities } from "../../src/host/transport-path";
import type { NatsToken } from "../../src/nats-credential";
import { rightsTo, SESSION } from "./hub-bench";

const key = await newDpopKey();

export const NATIVE_CAPABLE: NativePathCapabilities = {
  host: "claude",
  durableRecords: true,
  confirmsDurableWrites: true,
  removalRequestsAndReports: true,
  library: { roleMail: true, sessionMailR7ToR11: true },
  listenerSocket: false,
  codexTakeBackApproved: false,
};

export function pathToken(accessToken: string, path: string, pathProblem = ""): NatsToken {
  return {
    key,
    session: SESSION,
    renewsAt: Date.now() + 3_600_000,
    token: {
      accessToken,
      tokenType: "DPoP",
      expiresAt: new Date(Date.now() + 7_200_000),
      credentialId: "credential",
      credentialExpiresAt: null,
      scope: "",
      approveRequest: null,
      path,
      pathPlace: null,
      pathProblem,
      listDiffers: "",
      authority: rightsTo("ACME"),
    },
  };
}
