import { queryOptions, useQuery } from "@tanstack/react-query";

import { api } from "../../../api/client";

export const credentialCapabilitiesQuery = () =>
  queryOptions({
    queryKey: ["credential-capabilities"],
    queryFn: () => api.getCredentialCapabilities(),
    staleTime: Number.POSITIVE_INFINITY,
  });

export function useMachineCodePage(): boolean {
  const capabilities = useQuery(credentialCapabilitiesQuery());
  return capabilities.data?.machine_code_page ?? false;
}

export function useDispatchSignIn(): boolean {
  const capabilities = useQuery(credentialCapabilitiesQuery());
  return (
    capabilities.data?.machine_code_page === true && capabilities.data.dispatch_sign_in === true
  );
}
