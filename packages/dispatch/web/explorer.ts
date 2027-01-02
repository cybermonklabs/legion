import { startExplorer } from "@legion/stack-explorer";
import { connectExplorerFrame } from "@legion/stack-explorer/frame";
import "@legion/stack-explorer/style.css";

const status = document.querySelector<HTMLElement>("#explorer-status");
if (status) {
  if (window.parent === window) {
    status.textContent = "Open the stack explorer from a project's Architecture tab.";
  } else {
    void startExplorer(connectExplorerFrame(window)).then(
      () => {
        status.hidden = true;
      },
      (error: unknown) => {
        const retry = document.createElement("button");
        retry.type = "button";
        retry.textContent = "Retry";
        retry.onclick = () => window.location.reload();
        status.replaceChildren("Could not open the stack explorer. ", retry);
        console.error(error);
      }
    );
  }
}
