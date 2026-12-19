/** Builders for credential request answers. */
import { defineBuilder } from "../answer";

export const credentialRequests = defineBuilder(
  {
    name: "credentialRequests",
    route: "/api/v1/credential-requests",
    method: "GET",
    status: 200,
  },
  {
    pending: [],
  }
);

/** `GET /api/v1/credentials/capabilities`: what the credential pages may offer, as the fake
 *  broker's metadata says it: the device grant served, and no Dispatch sign-ins. The Inbox's
 *  credential requests read it beside a pending request. */
export const credentialCapabilities = defineBuilder(
  {
    name: "credentialCapabilities",
    route: "/api/v1/credentials/capabilities",
    method: "GET",
    status: 200,
  },
  {
    machine_code_page: true,
    dispatch_sign_in: false,
  }
);

/** `GET /api/v1/machine-logins`: the machine sign-ins the reader launched, none by default. */
export const machineLogins = defineBuilder(
  {
    name: "machineLogins",
    route: "/api/v1/machine-logins",
    method: "GET",
    status: 200,
  },
  {
    credentials: [],
  }
);

/** `GET /api/v1/credential-grants`: the standing grants the reader approved, none by default. */
export const credentialGrants = defineBuilder(
  {
    name: "credentialGrants",
    route: "/api/v1/credential-grants",
    method: "GET",
    status: 200,
  },
  {
    grants: [],
  }
);

/** `GET /api/v1/me/agent-tokens`: the reader's agent tokens, none by default. */
export const agentTokens = defineBuilder(
  {
    name: "agentTokens",
    route: "/api/v1/me/agent-tokens",
    method: "GET",
    status: 200,
  },
  []
);
