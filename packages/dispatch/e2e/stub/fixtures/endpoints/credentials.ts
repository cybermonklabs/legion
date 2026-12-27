import { answers, type Endpoint } from "../endpoint";

/** What a page that lists a pending credential request reads beside it: the ways the reader can
 *  approve one. */
export const credentialEndpoints: readonly Endpoint[] = [
  {
    answer: (world) => answers(world.credentialCapabilities),
    method: "GET",
    path: "/api/v1/credentials/capabilities",
  },
];
