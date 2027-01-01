import { testNamedCases } from "../referenced-by-model-explore-fixture";
import { OWNER } from "../referenced-by-model-owner-fixture";

testNamedCases(OWNER, "read again, refresh fails after the end, reopened", 0);
