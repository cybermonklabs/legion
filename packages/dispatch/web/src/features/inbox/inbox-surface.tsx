import { InboxPage as Page } from "../../inbox-page";
import { useWarmCompose } from "./ComposeDialog";

export { InboxDrawer } from "./InboxDrawer";

export function InboxPage() {
  useWarmCompose();
  return <Page />;
}
