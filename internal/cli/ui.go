package cli

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"
)

func (a *app) say(format string, args ...any) {
	fmt.Fprintf(a.out, format+"\n", args...)
}

func (a *app) warn(format string, args ...any) {
	fmt.Fprintf(a.errw, "warning: "+format+"\n", args...)
}

// confirm asks a yes/no question. With --yes it answers yes. Without a
// terminal to ask on, it refuses rather than guess.
func (a *app) confirm(question string) (bool, error) {
	if a.o.yes {
		return true, nil
	}
	st, err := a.in.Stat()
	if err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return false, errors.New("rexpkg needs to ask before this change: run it in a terminal, or pass --yes")
	}
	fmt.Fprintf(a.out, "%s [y/N] ", question)
	line, _ := bufio.NewReader(a.in).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimRight(string(r[:n-1]), " ,.") + "…"
}

func indent(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}
	return strings.Join(lines, "\n")
}
