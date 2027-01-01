package apicode

// MarkedDocumentDeleted is an item of a marks write on a deleted document (PATCH /api/v2/me/marks). Its
// answer names the document by the id as the item sent it, and has no body of its own, as that of
// DocumentDeleted has.
var MarkedDocumentDeleted = Condition{"marked document deleted"}
