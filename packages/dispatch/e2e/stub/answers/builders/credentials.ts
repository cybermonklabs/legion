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
