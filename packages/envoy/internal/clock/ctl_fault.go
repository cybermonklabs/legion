// Planted fault (scratch, INFRA-6469): a type error in an envoy package envoy-infra imports.
package clock

var ctlPlantedFault int = "not an int"
