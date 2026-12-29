package going

import (
	"context"
	"fmt"
	"os"
	"strings"
)

type FileTokenSource struct {
	Path string
}

func (s FileTokenSource) Token(context.Context) (string, error) {
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		return "", fmt.Errorf("read the token file: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("the token file %s is empty", s.Path)
	}
	return token, nil
}
