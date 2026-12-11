package claimwalk

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// WriteStatements writes statements to w as ReadStatements reads them: a line for each, its Key,
// a tab and its Text. A statement must read back as itself: its package and function non-empty
// and with no space, tab or newline, its order positive, and its text with no tab or newline.
// The walk flattens each text, which leaves no tab or newline in it, and names a function by its
// Go name or Type.Method; but the function it names for a statement in a package variable's
// initializer, "declaration" and the variables' names, holds a space. WriteStatements refuses a
// statement that cannot be such a line, naming it, and then writes nothing to w.
func WriteStatements(w io.Writer, statements []Statement) error {
	var out strings.Builder
	for _, statement := range statements {
		if err := lineError(statement); err != nil {
			return fmt.Errorf("%s (%s:%d) cannot be written as a line of its key, a tab and its text: %w", statement.Key(), statement.File, statement.Line, err)
		}
		out.WriteString(statement.Key())
		out.WriteByte('\t')
		out.WriteString(statement.Text)
		out.WriteByte('\n')
	}
	_, err := io.WriteString(w, out.String())
	return err
}

// lineError is why statement's line would not read back as statement, or nil.
func lineError(statement Statement) error {
	switch {
	case statement.Package == "" || strings.ContainsAny(statement.Package, " \t\n"):
		return fmt.Errorf("its package %q is empty or holds a space, a tab or a newline", statement.Package)
	case statement.Function == "" || strings.ContainsAny(statement.Function, " \t\n"):
		return fmt.Errorf("its function %q is empty or holds a space, a tab or a newline", statement.Function)
	case statement.Order < 1:
		return fmt.Errorf("its order %d is not positive", statement.Order)
	case strings.ContainsAny(statement.Text, "\t\n"):
		return fmt.Errorf("its text %q holds a tab or a newline", statement.Text)
	}
	return nil
}

// ReadStatements reads the lines WriteStatements writes, each a statement's package, function,
// order and text; File and Line, which no line holds, stay empty. It refuses a line, naming it by
// its number, that holds no tab or a second one, whose key is not a package, a function and an
// order parted by single spaces, or whose order is not a positive integer as Key writes it.
func ReadStatements(r io.Reader) ([]Statement, error) {
	var statements []Statement
	lines := bufio.NewReader(r)
	for number := 1; ; number++ {
		line, err := lines.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("read line %d: %w", number, err)
		}
		if line == "" {
			return statements, nil
		}
		line = strings.TrimSuffix(line, "\n")
		statement, err := readLine(line)
		if err != nil {
			return nil, fmt.Errorf("line %d, %q: %w", number, line, err)
		}
		statements = append(statements, statement)
	}
}

// readLine is the statement one line of WriteStatements holds.
func readLine(line string) (Statement, error) {
	key, text, found := strings.Cut(line, "\t")
	if !found {
		return Statement{}, errors.New("it holds no tab between a key and a text")
	}
	if strings.Contains(text, "\t") {
		return Statement{}, errors.New("it holds a second tab")
	}
	fields := strings.Split(key, " ")
	if len(fields) != 3 || fields[0] == "" || fields[1] == "" {
		return Statement{}, fmt.Errorf("its key %q is not a package, a function and an order parted by single spaces", key)
	}
	order, err := strconv.Atoi(fields[2])
	if err != nil || order < 1 || strconv.Itoa(order) != fields[2] {
		return Statement{}, fmt.Errorf("its order %q is not a positive integer as Key writes it", fields[2])
	}
	return Statement{Package: fields[0], Function: fields[1], Order: order, Text: text}, nil
}
