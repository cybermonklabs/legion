import { QueryClientProvider } from "@tanstack/react-query";
import { createRoot } from "react-dom/client";
import { App } from "./app";
import { activityQueryClient } from "./query-client";
import "./styles.css";

const root = document.getElementById("root");
if (!root) throw new Error("Activity needs a root element.");
const client = activityQueryClient();

createRoot(root).render(
  <QueryClientProvider client={client}>
    <App />
  </QueryClientProvider>
);
