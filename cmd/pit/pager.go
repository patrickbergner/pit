package main

import (
	"fmt"
	"os"
	"strings"
	"sync/atomic"

	"github.com/patrickbergner/pit/internal/git"
	"github.com/patrickbergner/pit/internal/ui"
)

// stdoutTerminal reports whether stdout is a terminal, which is when pit pages; tests replace it.
var stdoutTerminal = func() bool { return ui.Terminal(os.Stdout) }

// pagerQuit is set when the pager ends before pit is done writing to it, as when the user quits it early; commands then stop.
var pagerQuit atomic.Bool

// pager is a running pager that pit's output goes through.
type pager struct {
	name           string
	in             *os.File   // the pager's input, which os.Stdout (and os.Stderr) point to while it runs
	stdout, stderr *os.File   // the real ones
	done           chan error // gets how the pager ended
}

// startPager sends stdout, and stderr if that is a terminal too, through the pager git would use (GIT_PAGER, core.pager, PAGER, else
// less), the way git runs its own: through the shell, with LESS=FRX and LV=-c unless they are set. It returns nil when stdout isn't a
// terminal, the pager is cat or none could be started; then the output goes where it went.
func startPager(root string) *pager {
	if !stdoutTerminal() {
		return nil
	}
	name, err := git.Output(root, "var", "GIT_PAGER")
	if name = strings.TrimSpace(name); err != nil || name == "" || name == "cat" {
		return nil
	}
	cmd := shellCommand(name)
	if cmd == nil {
		return nil
	}
	for _, kv := range []string{"LESS=FRX", "LV=-c"} {
		if k, _, _ := strings.Cut(kv, "="); os.Getenv(k) == "" {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil
	}
	p := &pager{name: name, in: w, stdout: os.Stdout, stderr: os.Stderr, done: make(chan error, 1)}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = r, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		return nil
	}
	r.Close()
	go func() {
		err := cmd.Wait()
		pagerQuit.Store(true)
		p.done <- err
	}()
	os.Stdout = w
	if ui.Terminal(p.stderr) {
		os.Stderr = w
	}
	git.SetPagerInUse()
	return p
}

// stop ends the pager's input, waits until the user has quit it and gives pit its stdout and stderr back. It reports whether the pager had
// quit before, without showing everything, or the error if it failed, as when it isn't installed: then what pit printed is lost.
func (p *pager) stop() (quitEarly bool, err error) {
	quitEarly = pagerQuit.Load()
	p.in.Close()
	err = <-p.done
	os.Stdout, os.Stderr = p.stdout, p.stderr
	if err != nil {
		return false, fmt.Errorf("the pager '%s' failed (%v); --no-pager prints without it", p.name, err)
	}
	return quitEarly, nil
}
