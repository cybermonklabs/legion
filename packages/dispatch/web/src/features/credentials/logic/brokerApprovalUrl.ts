import { safeExternalHref } from "../../../lib/external-href";

export function brokerApprovalUrl(approveUrl: string | undefined): string | null {
  return approveUrl === undefined ? null : safeExternalHref(approveUrl);
}
