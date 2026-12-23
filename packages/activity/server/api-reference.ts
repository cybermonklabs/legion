import { z } from "zod";
import { wireInstants } from "../shared/wire-time";
import { type ApiContract, apiContracts } from "./api-input";

const failure = z.object({
  stage: z
    .string()
    .describe(
      "The stage that failed: routing, validation, configuration, store, model, upstream, deadline, or server."
    ),
  message: z.string(),
  error: z.string().describe("The same human-readable message for existing clients."),
  operation: z.string().optional(),
  issues: z
    .array(z.object({ field: z.string(), message: z.string(), received: z.unknown().optional() }))
    .optional(),
});

function withoutDialect(schema: z.ZodType) {
  const { $schema: _, ...properties } = z.toJSONSchema(schema, { io: "input" });
  return properties;
}

function parameters(contract: ApiContract) {
  return Object.entries(contract.query.shape).map(([name, field]: [string, z.ZodType]) => {
    const { description, example, ...schema } = withoutDialect(field);
    return { name, in: "query", required: !field.isOptional(), description, example, schema };
  });
}

const errorResponse = {
  description: "The API could not complete this request",
  content: { "application/json": { schema: withoutDialect(failure) } },
};
interface ResponseSchema {
  type: string | string[];
  format?: string;
  properties?: Record<string, ResponseSchema>;
  items?: ResponseSchema;
  prefixItems?: ResponseSchema[];
}

function responseSchema(path: string): ResponseSchema {
  const root: ResponseSchema = { type: "object" };
  for (const field of wireInstants(path)) {
    const parts = field.split(".");
    let node = root;
    for (const [index, part] of parts.entries()) {
      const next = parts[index + 1];
      const type =
        next === undefined
          ? ["string", "null"]
          : next === "*" || /^\d+$/.test(next)
            ? ["array", "null"]
            : ["object", "null"];
      if (part === "*") {
        node.items ??= { type };
        node = node.items;
      } else if (/^\d+$/.test(part)) {
        node.prefixItems ??= [];
        const tuple = node.prefixItems;
        const offset = Number(part);
        while (tuple.length <= offset) tuple.push({ type: "number" });
        const item = { type };
        tuple[offset] = item;
        node = item;
      } else {
        node.properties ??= {};
        const property = node.properties[part] ?? { type };
        node.properties[part] = property;
        node = property;
      }
      if (next === undefined) node.format = "date-time";
    }
  }
  return root;
}

const paths = Object.fromEntries(
  Object.entries(apiContracts).map(([path, contract]) => [
    path,
    {
      [contract.method.toLowerCase()]: {
        summary: contract.summary,
        operationId: path.slice(5).replaceAll(/[/-]/g, "_"),
        parameters: parameters(contract),
        ...(contract.body
          ? {
              requestBody: {
                required: true,
                content: {
                  "application/json": {
                    schema: withoutDialect(contract.body),
                    example: contract.example?.body,
                  },
                },
              },
            }
          : {}),
        responses: {
          "200": {
            description:
              "Activity records. Absolute timestamps use ISO 8601 in UTC; durations with an Ms suffix are milliseconds.",
            content: { "application/json": { schema: responseSchema(path) } },
          },
          default: errorResponse,
        },
        ...(wireInstants(path).length ? { "x-response-utc-fields": wireInstants(path) } : {}),
      },
    },
  ])
);

export const openApi = {
  openapi: "3.1.0",
  info: {
    title: "Legion Activity API",
    version: "1.0.0",
    description:
      "Read agent activity and recorded delivery. Absolute times in responses are UTC ISO 8601; durations remain numeric with their stated unit.",
  },
  servers: [{ url: "/" }],
  paths: {
    "/api": {
      get: {
        summary: "Open the runnable API guide",
        responses: { "200": { description: "API guide HTML" } },
      },
    },
    "/api/openapi.json": {
      get: {
        summary: "Read this OpenAPI description",
        responses: { "200": { description: "OpenAPI document" } },
      },
    },
    ...paths,
  },
};

const html = (value: unknown) =>
  String(value)
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;");

function curl(path: string, contract: ApiContract) {
  if (path === "/api/timeline/transcript")
    return [
      "row=$(curl --fail-with-body -sS \"$ACTIVITY_URL/api/timeline\" | jq -er '.sessions[0] | [.id,.host] | @tsv') &&",
      "IFS=$(printf '\\t') read -r session host <<EOF\n$row\nEOF\n",
      'curl --fail-with-body --get "$ACTIVITY_URL/api/timeline/transcript" --data-urlencode "session=$session" --data-urlencode "host=$host"',
    ].join("\n");
  if (contract.example?.write)
    return [
      'id=$(curl --fail-with-body -sS "$ACTIVITY_URL/api/discovery" | jq -er \'first(.candidates[] | select(.status == "candidate") | .id)\') &&',
      'curl --fail-with-body "$ACTIVITY_URL/api/discovery/decision" -H \'Content-Type: application/json\' -d "{\\"id\\":$id,\\"status\\":\\"confirmed\\"}"',
    ].join("\n");
  const query = contract.example?.query ? `?${new URLSearchParams(contract.example.query)}` : "";
  const body = contract.example?.body
    ? ` -H 'Content-Type: application/json' -d '${JSON.stringify(contract.example.body)}'`
    : "";
  return `curl --fail-with-body "$ACTIVITY_URL${path}${query}"${body}`;
}

function entry(path: string, contract: ApiContract) {
  const params = parameters(contract);
  const props = contract.body
    ? Object.entries(contract.body.shape).map(([name, schema]: [string, z.ZodType]) => {
        const { description, example } = withoutDialect(schema);
        return { name, required: !schema.isOptional(), description, example };
      })
    : [];
  const rows = [...params, ...props]
    .map(
      (field) =>
        `<tr><th><code>${html(field.name)}</code></th><td>${html(field.required ? "Required. " : "Optional. ")}${html(field.description ?? "")}</td><td><code>${html(field.example ?? "—")}</code></td></tr>`
    )
    .join("");
  const query = contract.example?.query ? `?${new URLSearchParams(contract.example.query)}` : "";
  const form = contract.example?.write
    ? '<p class="warn">This example records a decision. First choose a candidate from the Discovery response.</p>'
    : `<form data-url="${html(path + query)}" data-method="${contract.method}" data-body="${html(contract.example?.body ? JSON.stringify(contract.example.body) : "")}"><button type="submit">${path.endsWith("/transcript") ? "Read a recorded session" : "Run default example"}</button><pre hidden></pre></form>`;
  return `<details><summary><code>${contract.method} ${html(path)}</code> <span>${html(contract.summary)}</span></summary>${rows ? `<table><thead><tr><th>Parameter</th><th>Meaning and default</th><th>Example</th></tr></thead><tbody>${rows}</tbody></table>` : "<p>No parameters.</p>"}<pre><code>${html(curl(path, contract))}</code></pre>${form}</details>`;
}

export function referencePage() {
  return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="color-scheme" content="light dark"><title>Activity API</title><style>
  body{font:15px/1.55 system-ui,sans-serif;max-width:58rem;margin:0 auto;padding:1.5rem;color:CanvasText;background:Canvas}a{color:LinkText}h1{line-height:1.15;margin:.5rem 0}details{border:1px solid GrayText;border-radius:.5rem;padding:.8rem 1rem;margin:.7rem 0}summary{cursor:pointer}summary span{display:inline-block;margin-left:.4rem}table{width:100%;text-align:left;border-collapse:collapse;margin-top:1rem}th,td{border-bottom:1px solid GrayText;padding:.4rem;vertical-align:top;overflow-wrap:anywhere}pre{white-space:pre-wrap;overflow-wrap:anywhere;max-height:22rem;overflow:auto;padding:.75rem;border:1px solid GrayText;border-radius:.35rem}button{font:inherit;padding:.35rem .7rem}.warn{font-weight:600}code{font-size:.9em} @media(max-width:460px){body{padding:.9rem}summary span{display:block;margin-left:0}}
  </style></head><body><header><a href="/">Activity</a> · <a href="/api/openapi.json">OpenAPI JSON</a><h1>Activity API</h1><p>Read recorded work across issue trees or across the running fleet. The examples use the same service as this page.</p></header><p>Set <code>ACTIVITY_URL</code> to this service's origin for shell examples. Requests accept ISO 8601 times with an offset. Responses use UTC. An error contains a stage, a message, and field details when available.</p>${Object.entries(
    apiContracts
  )
    .map(([path, contract]) => entry(path, contract))
    .join("")}
<script>document.addEventListener('submit',async(event)=>{const form=event.target;if(!(form instanceof HTMLFormElement)||!form.dataset.url)return;event.preventDefault();const output=form.querySelector('pre');output.hidden=false;output.textContent='Reading…';try{let url=form.dataset.url;if(url.endsWith('/transcript')){const r=await fetch('/api/timeline');const t=await r.json();if(!r.ok)throw Error(t.message);const first=t.sessions[0];if(!first)throw Error('No recorded session in the default window.');url+='?'+new URLSearchParams({session:first.id,host:first.host});}const init={method:form.dataset.method};if(form.dataset.body){init.headers={'Content-Type':'application/json'};init.body=form.dataset.body;}const r=await fetch(url,init);output.textContent=r.status+' '+r.statusText+'\\n'+JSON.stringify(await r.json(),null,2);}catch(e){output.textContent=e instanceof Error?e.message:String(e);}});</script></body></html>`;
}
