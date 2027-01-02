package apicode

import "net/http"

var (
	ComponentNotFound  = v2Only("COMPONENT_NOT_FOUND", http.StatusNotFound, "No component the caller can see has the address the request names.")
	ConstraintNotFound = v2Only("CONSTRAINT_NOT_FOUND", http.StatusNotFound, "No constraint the caller can see has the id the request names.")
	LensNotFound       = v2Only("LENS_NOT_FOUND", http.StatusNotFound, "No lens the caller can see has the id the request names.")
	LensKindNotFound   = v2Only("LENS_KIND_NOT_FOUND", http.StatusNotFound, "No kind of lens has the slug the request names.")
	RiskNotFound       = v2Only("RISK_NOT_FOUND", http.StatusNotFound, "No risk the caller can see has the id the request names.")
)

// Each of these is a node of its kind that a request names by its address, and that nothing holds or
// the caller may not see.
var (
	ComponentMissing    = shared("component missing", ComponentNotFound)
	ConstraintMissing   = shared("constraint missing", ConstraintNotFound)
	LensMissing         = shared("lens missing", LensNotFound)
	LensKindNodeMissing = shared("lens kind node missing", LensKindNotFound)
	RiskMissing         = shared("risk missing", RiskNotFound)
)
