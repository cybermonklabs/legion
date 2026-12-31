import { queryOptions } from "@tanstack/react-query";

import { api } from "../../../api/client";

export const credentialGrantsQuery = () =>
  queryOptions({
    queryKey: ["credential-grants"],
    queryFn: async () => {
      const { grants } = await api.getCredentialGrants();
      if (!Array.isArray(grants))
        throw new TypeError("The live grants were answered with no list.");
      return grants;
    },
  });
