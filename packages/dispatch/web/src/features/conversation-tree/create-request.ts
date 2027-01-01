import type { WriteRequest } from "../../api/client";
import { parseDispatchReference } from "../refs/routes";
import { nodeOperationsRequest } from "./conversation-wire";
import type { Line } from "./tree-lines";

export function createRequest(
  issueKey: string,
  line: Line,
  under: string,
  after?: string,
  respondsTo?: string
): WriteRequest | undefined {
  const text = line.text.trim();
  const issue = encodeURIComponent(issueKey);
  const place = after === undefined ? { under } : { after, under };
  const responds = respondsTo === undefined ? {} : { responds_to: respondsTo };
  switch (line.kind) {
    case "post":
      return {
        body: { body: text, ...place, ...responds },
        method: "POST",
        path: `/api/v2/issues/${issue}/comments`,
      };
    case "question":
      return {
        body: {
          question: text,
          ...(line.options === undefined ? {} : { options: line.options }),
          ...(line.multiple === true ? { multiple: true } : {}),
          ...place,
          ...responds,
        },
        method: "POST",
        path: `/api/v2/issues/${issue}/asks`,
      };
    case "requirement":
      return nodeOperationsRequest(issueKey, [
        { kind: "requirement", op: "create", text, ...place },
      ]);
    case "check": {
      if (parseDispatchReference(under)?.kind !== "requirement") return undefined;
      const negative = line.negative?.trim() ?? "";
      return nodeOperationsRequest(issueKey, [
        {
          kind: "check",
          op: "create",
          serves: [under],
          text,
          ...(negative === "" ? {} : { fields: { negative_control: negative } }),
          ...place,
        },
      ]);
    }
  }
}
