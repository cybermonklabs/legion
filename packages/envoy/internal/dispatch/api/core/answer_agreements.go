package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func AgreementToken(tokenID, session, tokenName *string, sessionProven bool) *model.MyAgreementToken {
	if tokenID == nil && session == nil {
		return nil
	}
	token := &model.MyAgreementToken{}
	if tokenID != nil {
		token.TokenID = *tokenID
	}
	if session != nil {
		token.Session = *session
		token.SessionProven = sessionProven
	}
	if tokenName != nil {
		token.TokenName = *tokenName
	}
	return token
}
