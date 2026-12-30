import { queryOptions } from "@tanstack/react-query";

import { api } from "../../../api/client";

export const signInsQuery = () =>
  queryOptions({
    queryKey: ["signins"],
    queryFn: () => api.getSignIns(),
  });

const THUMBPRINT_SHOWN = 12;

export function shortThumbprint(thumbprint: string): string {
  return thumbprint.length > THUMBPRINT_SHOWN
    ? `${thumbprint.slice(0, THUMBPRINT_SHOWN)}…`
    : thumbprint;
}
