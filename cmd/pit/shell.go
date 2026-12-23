package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/patrickbergner/pit/internal/git"
)

// pit runs the pager and the editor that git would use as git runs its own: their settings are command lines for the shell.

// shellCommand returns the command that runs a command line through the shell, with args added to it: through sh, which on Windows is the
// one of Git for Windows, with its usr/bin on PATH for less and vim. Without a shell, a plain program name runs directly. It returns nil if
// neither works.
func shellCommand(line string, args ...string) *exec.Cmd {
	sh, bin := shell()
	if sh == "" {
		if strings.ContainsAny(line, " \t'\"|&;<>()$`\\*?[#~=%") {
			return nil
		}
		path, err := exec.LookPath(line)
		if err != nil {
			return nil
		}
		cmd := exec.Command(path, args...)
		cmd.Env = os.Environ()
		return cmd
	}
	if len(args) > 0 {
		args = append([]string{line}, args...) // $0, then "$@"
		line += ` "$@"`
	}
	cmd := exec.Command(sh, append([]string{"-c", line}, args...)...)
	cmd.Env = os.Environ()
	if bin != "" {
		cmd.Env = append(cmd.Env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	return cmd
}

// shell finds sh: on PATH, or on Windows in the Git for Windows installation that git comes from, whose usr/bin it also returns.
func shell() (sh, bin string) {
	if path, err := exec.LookPath("sh"); err == nil {
		return path, ""
	}
	if runtime.GOOS != "windows" {
		return "", ""
	}
	gitExe, err := git.Path()
	if err != nil {
		return "", ""
	}
	// git.exe is in cmd/, bin/, mingw64/bin/ or mingw64/libexec/git-core/ of the installation
	for dir, i := filepath.Dir(gitExe), 0; i < 4; dir, i = filepath.Dir(dir), i+1 {
		bin := filepath.Join(dir, "usr", "bin")
		if _, err := os.Stat(filepath.Join(bin, "sh.exe")); err == nil {
			return filepath.Join(bin, "sh.exe"), bin
		}
	}
	return "", ""
}

// edit opens file in the editor git would use in dir (GIT_EDITOR, core.editor, VISUAL, EDITOR, else vi) and waits until it is closed. Like
// git, it fails if the editor does, as after :cq in vim, which is how to call off what the file is for.
func edit(dir, file string) error {
	editor, err := git.Output(dir, "var", "GIT_EDITOR")
	if err != nil || editor == "" {
		return errors.New("git has no editor to use in this terminal")
	}
	cmd := shellCommand(editor, filepath.ToSlash(file))
	if cmd == nil {
		return fmt.Errorf("the editor '%s' can't be started", editor)
	}
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = dir, os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("the editor '%s' failed (%v)", editor, err)
	}
	return stopped()
}
