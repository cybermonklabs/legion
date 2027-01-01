import { testNamedCases } from "../referenced-by-model-explore-fixture";
import { OWNER } from "../referenced-by-model-owner-fixture";

testNamedCases(OWNER, "read again, two counts during the walk", 1);
