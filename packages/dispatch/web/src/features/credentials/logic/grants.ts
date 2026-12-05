import { queryOptions } from "@tanstack/react-query";

import { readerOf } from "../../../api/read-purpose";

/** Every live grant the viewer may revoke, as `GrantsSection` lists them; its key is the one a
 *  revoke invalidates. */
export const credentialGrantsQuery = () =>
  queryOptions({
    queryKey: ["credential-grants"],
    queryFn: (context) => readerOf(context).getCredentialGrants(),
  });
