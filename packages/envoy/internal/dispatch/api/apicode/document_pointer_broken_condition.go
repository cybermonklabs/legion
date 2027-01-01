package apicode

// DocumentPointerBroken is a document holding a block whose pointer to another node breaks a rule,
// such as a plan_task that needs an issue and names no role.
var DocumentPointerBroken = Condition{"document's block pointer breaks a rule"}
