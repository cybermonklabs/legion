import { queryOptions } from "@tanstack/react-query";

import { readerOf } from "../../../api/read-purpose";

/** The viewer's live grants as the Live grants section (`GrantsSection`) lists them: the broker's
 *  grant list for the signed-in person. Its key is the one a revoke invalidates. */
export const credentialGrantsQuery = () =>
  queryOptions({
    queryKey: ["credential-grants"],
    queryFn: (context) => readerOf(context).getCredentialGrants(),
  });
