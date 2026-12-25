package contracts

import "unicode/utf8"

// ValidHistoryCursor applies the wire limit without interpreting or normalizing the cursor.
func ValidHistoryCursor(cursor string) bool {
	return len(cursor) > 0 && len(cursor) <= AgentStreamHistoryCursorBytes && utf8.ValidString(cursor)
}

// ValidTurnID applies the same nonempty code-point limit as the session's wire parser.
func ValidTurnID(turnID string) bool {
	return turnID != "" && utf8.RuneCountInString(turnID) <= AgentStreamTurnIDChars
}
