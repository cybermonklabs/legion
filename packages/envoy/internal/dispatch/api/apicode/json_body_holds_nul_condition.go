package apicode

// JSONBodyHoldsNUL is a JSON body with a string that holds U+0000, which Dispatch cannot store.
var JSONBodyHoldsNUL = Condition{"json body holds a nul character"}
