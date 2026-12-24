import { queryOptions } from "@tanstack/react-query";

import { api } from "../../../api/client";

export const machineLoginsQuery = () =>
  queryOptions({
    queryKey: ["machine-logins"],
    queryFn: () => api.getMachineLogins(),
  });

export function machineName({
  host,
  person,
  service,
}: {
  host: string;
  person?: string | null;
  service: string | null;
}): string {
  if (person != null) return `${host} (your pod)`;
  return service ? `${service} on ${host}` : host;
}
