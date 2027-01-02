import { Property, PropertyGroup } from "@legion/design/compositions";
import { Chip, CONTROL_WRAP } from "@legion/design/ui";
import { useState } from "react";

export const title = "Property groups";

const ROUTE = "https://example.com/dispatch/documents/CORE-42/plan-draft-v2";

const COMPONENTS = ["Dispatch web", "Design", "Envoy listener"] as const;

export function Page() {
  const [whereOpen, setWhereOpen] = useState(true);
  const [reviewOpen, setReviewOpen] = useState(false);
  const [pressed, setPressed] = useState("none");
  return (
    <div className="flex flex-col gap-6">
      <h1 className="text-xl font-semibold">Property groups</h1>
      <p role="status">Pressed: {pressed}</p>
      <div className="flex max-w-md flex-col gap-4" data-testid="wide-groups">
        <PropertyGroup
          fold={{ open: whereOpen, onOpenChange: setWhereOpen }}
          id="sample-where"
          marks={{ "data-testid": "where-group" }}
          title="Where it sits"
        >
          <Property label="Repository" marks={{ "data-testid": "repository-row" }}>
            legion
          </Property>
          <Property label="Components" marks={{ "data-testid": "components-row" }}>
            <div className={CONTROL_WRAP}>
              {COMPONENTS.map((name) => (
                <Chip key={name} label={name} onClick={() => setPressed(name)} size="page" wrap />
              ))}
            </div>
          </Property>
          <Property label="Messages go to" marks={{ "data-testid": "route-row" }}>
            {ROUTE}
          </Property>
          <Property label="All under it">None</Property>
        </PropertyGroup>
        <PropertyGroup
          fold={{ open: reviewOpen, onOpenChange: setReviewOpen }}
          id="sample-review"
          marks={{ "data-testid": "review-group" }}
          title="Review"
        >
          <Property label="Pull requests">#19800 The side-by-side run fails</Property>
          <Property label="Blocked by">None</Property>
        </PropertyGroup>
        <PropertyGroup id="sample-about" marks={{ "data-testid": "about-group" }} title="About">
          <Property label="Opened by">Robin Diaz</Property>
          <Property label="Collaborators">Robin Diaz, Ada Lovelace</Property>
          <Property label="Documents and files">None</Property>
        </PropertyGroup>
      </div>
      <div className="w-60" data-testid="narrow-groups">
        <PropertyGroup marks={{ "data-testid": "narrow-group" }} title="People">
          <Property label="Collaborators" marks={{ "data-testid": "narrow-row" }}>
            Robin Diaz
          </Property>
          <Property label="Messages go to">{ROUTE}</Property>
        </PropertyGroup>
      </div>
    </div>
  );
}
