import { IconButton } from "@legion/design/ui";
import type { ReactNode } from "react";

export function PhoneBackButton({
  label = "Back to the Inbox list",
  onBack,
}: {
  label?: string;
  onBack: () => void;
}): ReactNode {
  return <IconButton data-inbox-back="" icon="arrow-left" label={label} onClick={onBack} />;
}
