import { queryOptions } from "@tanstack/react-query";

import { api } from "../../../api/client";

export const credentialGrantsQuery = () =>
  queryOptions({
    queryKey: ["credential-grants"],
    queryFn: () => api.getCredentialGrants(),
  });
