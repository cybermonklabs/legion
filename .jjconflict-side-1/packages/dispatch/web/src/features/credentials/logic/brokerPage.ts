import { safeExternalHref } from "../../../lib/external-href";

export function brokerPage(approveUrl: string | undefined): string | null {
  return approveUrl === undefined ? null : safeExternalHref(approveUrl);
}
