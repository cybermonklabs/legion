import { configureDesign } from "@legion/design/config";
import { createRoot } from "react-dom/client";
import { Showcase } from "./families";
import "./styles.css";

configureDesign({ actionBounds: { sendMs: 30_000, requestMs: 30_000 }, searchMaxLength: 1000 });
const root = document.getElementById("root");
if (root === null) throw new Error("The consumer HTML has no root element.");
createRoot(root).render(<Showcase />);
