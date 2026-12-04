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
