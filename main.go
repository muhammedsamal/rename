package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/joho/godotenv"
	"google.golang.org/genai"
)

const (
	modelName   = "gemini-3-flash-preview"
	concurrency = 3
)

var mimeTypes = map[string]string{
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".webp": "image/webp",
}

type Format string

const (
	FormatNormal   Format = "normal"   // Golden Retriever Park
	FormatSentence Format = "sentence" // Golden retriever park
	FormatLower    Format = "lower"    // golden retriever park
	FormatDash     Format = "dash"     // golden-retriever-park
	FormatCustom   Format = "custom"   // user-defined template
)

var formatPatterns = map[Format]*regexp.Regexp{
	FormatNormal:   regexp.MustCompile(`^[A-Z][a-z]+( [A-Z][a-z]+)*$`),
	FormatSentence: regexp.MustCompile(`^[A-Z][a-z]+( [a-z]+)*$`),
	FormatLower:    regexp.MustCompile(`^[a-z]+( [a-z]+)*$`),
	FormatDash:     regexp.MustCompile(`^[a-z]+(-[a-z]+)*$`),
}

var formatPrompts = map[Format]string{
	FormatNormal:   "Respond with Title Case words separated by spaces, e.g. Golden Retriever Park",
	FormatSentence: "Respond with Sentence case words separated by spaces, e.g. Golden retriever park",
	FormatLower:    "Respond with all lowercase words separated by spaces, e.g. golden retriever park",
	FormatDash:     "Respond with all lowercase words separated by hyphens, e.g. golden-retriever-park",
	FormatCustom:   "Respond with a concise descriptive name using lowercase words separated by hyphens, e.g. golden-retriever-park",
}

func validateFormat(name string, state *State) bool {
	f := state.Format
	if f == FormatCustom || f == "" {
		// for custom, just check {name} placeholder result is non-empty
		return name != ""
	}
	re, ok := formatPatterns[f]
	if !ok {
		return name != ""
	}
	return re.MatchString(name)
}

// State persisted to disk
type State struct {
	FolderPath   string            `json:"folder_path"`
	OldPaths     []string          `json:"old_paths,omitempty"`
	Renamed      map[string]string `json:"renamed"`
	Concurrency  int               `json:"concurrency,omitempty"`
	Format       Format            `json:"format,omitempty"`
	CustomFormat string            `json:"custom_format,omitempty"` // e.g. "photo_{name}"
}

func statePath() string {
	dir, _ := os.UserCacheDir()
	return filepath.Join(dir, "rename", "state.json")
}

func loadState() State {
	s := State{Renamed: map[string]string{}}
	data, err := os.ReadFile(statePath())
	if err != nil {
		return s
	}
	json.Unmarshal(data, &s)
	if s.Renamed == nil {
		s.Renamed = map[string]string{}
	}
	return s
}

func saveState(s State) {
	path := statePath()
	os.MkdirAll(filepath.Dir(path), 0700)
	data, _ := json.MarshalIndent(s, "", "  ")
	os.WriteFile(path, data, 0600)
}

func updatePath(state *State, newPath string) {
	if state.FolderPath != "" && state.FolderPath != newPath {
		state.OldPaths = append(state.OldPaths, state.FolderPath)
		state.Renamed = map[string]string{}
	}
	state.FolderPath = newPath
}

func applyFormat(name string, state *State) string {
	// name comes in as raw AI output (may have spaces or hyphens)
	words := strings.FieldsFunc(name, func(r rune) bool {
		return r == '-' || r == '_' || unicode.IsSpace(r)
	})

	switch state.Format {
	case FormatNormal:
		for i, w := range words {
			if len(w) > 0 {
				words[i] = strings.ToUpper(w[:1]) + strings.ToLower(w[1:])
			}
		}
		return strings.Join(words, " ")
	case FormatSentence:
		for i, w := range words {
			if i == 0 && len(w) > 0 {
				words[i] = strings.ToUpper(w[:1]) + strings.ToLower(w[1:])
			} else {
				words[i] = strings.ToLower(w)
			}
		}
		return strings.Join(words, " ")
	case FormatLower:
		return strings.ToLower(strings.Join(words, " "))
	case FormatCustom:
		base := strings.ToLower(strings.Join(words, "-"))
		return strings.ReplaceAll(state.CustomFormat, "{name}", base)
	default: // dash (default)
		return strings.ToLower(strings.Join(words, "-"))
	}
}

func askFormat(reader *bufio.Reader, state *State) {
	current := string(state.Format)
	if current == "" {
		current = "dash (default)"
	}
	fmt.Printf(`
Naming format [current: %s]:
  1. Normal Case   (Golden Retriever Park)
  2. Sentence case (Golden retriever park)
  3. all lower     (golden retriever park)
  4. dash-case     (golden-retriever-park)
  5. Custom        (you define the pattern)
`, current)
	choice := strings.TrimSpace(func() string {
		fmt.Print("Choose (1-5): ")
		line, _ := reader.ReadString('\n')
		return line
	}())

	switch choice {
	case "1":
		state.Format = FormatNormal
	case "2":
		state.Format = FormatSentence
	case "3":
		state.Format = FormatLower
	case "4":
		state.Format = FormatDash
	case "5":
		state.Format = FormatCustom
		fmt.Println("  Use {name} as placeholder for the generated name.")
		fmt.Print("  Pattern (e.g. photo_{name}): ")
		line, _ := reader.ReadString('\n')
		state.CustomFormat = strings.TrimSpace(line)
	default:
		fmt.Println("  invalid choice, keeping current format.")
		return
	}
	saveState(*state)
	fmt.Printf("  format saved: %s\n", state.Format)
}

func ask(reader *bufio.Reader, prompt string) string {
	fmt.Print(prompt)
	line, _ := reader.ReadString('\n')
	return strings.TrimSpace(line)
}

func analyze(ctx context.Context, client *genai.Client, imagePath, mimeType string, state *State) (string, error) {
	data, err := os.ReadFile(imagePath)
	if err != nil {
		return "", err
	}

	formatHint := formatPrompts[state.Format]
	if formatHint == "" {
		formatHint = formatPrompts[FormatDash]
	}

	userPrompt := fmt.Sprintf(
		"Analyze this image and respond with a single descriptive filename. %s. No explanations, no bullets, no file extension.",
		formatHint,
	)

	systemPrompt := fmt.Sprintf(
		"You are an image analysis expert. Analyze the image and respond with ONLY a single descriptive filename. %s. No bullets, no explanations, no file extension.",
		formatHint,
	)

	parts := []*genai.Part{
		genai.NewPartFromText(userPrompt),
		genai.NewPartFromBytes(data, mimeType),
	}
	contents := []*genai.Content{genai.NewContentFromParts(parts, genai.RoleUser)}

	config := &genai.GenerateContentConfig{
		SystemInstruction: genai.NewContentFromText(systemPrompt, genai.RoleUser),
		Temperature:       genai.Ptr[float32](0.7),
		TopP:              genai.Ptr[float32](0.95),
		TopK:              genai.Ptr[float32](40),
		MaxOutputTokens:   256,
	}

	const maxRetries = 3
	var lastErr error
	for attempt := range maxRetries {
		if attempt > 0 {
			// Tighten the prompt on retries
			config.SystemInstruction = genai.NewContentFromText(
				systemPrompt+" Return ONLY the filename, nothing else. No extra text.",
				genai.RoleUser,
			)
		}

		result, err := client.Models.GenerateContent(ctx, modelName, contents, config)
		if err != nil {
			lastErr = fmt.Errorf("attempt %d: %w", attempt+1, err)
			continue
		}

		raw := strings.TrimSpace(result.Text())
		for _, line := range strings.Split(raw, "\n") {
			line = strings.TrimSpace(strings.Trim(line, "*•`"))
			lower := strings.ToLower(line)
			if line == "" || strings.HasPrefix(lower, "here") || strings.HasPrefix(lower, "suggested") {
				continue
			}
			name := applyFormat(line, state)
			if validateFormat(name, state) {
				return name, nil
			}
			lastErr = fmt.Errorf("attempt %d: response %q failed format validation", attempt+1, name)
			break
		}
	}
	return "", fmt.Errorf("failed after %d attempts, skipping image: %w", maxRetries, lastErr)
}

func processImage(ctx context.Context, client *genai.Client, path string, sem chan struct{}, wg *sync.WaitGroup, state *State, mu *sync.Mutex) {
	defer wg.Done()
	sem <- struct{}{}
	defer func() { <-sem }()

	filename := filepath.Base(path)
	ext := strings.ToLower(filepath.Ext(filename))

	name, err := analyze(ctx, client, path, mimeTypes[ext], state)
	if err != nil {
		fmt.Printf("  error   %s: %v\n", filename, err)
		return
	}

	newFilename := name + ext
	newPath := filepath.Join(filepath.Dir(path), newFilename)
	if err := os.Rename(path, newPath); err != nil {
		fmt.Printf("  error   %s -> %s: %v\n", filename, newFilename, err)
		return
	}

	fmt.Printf("  renamed %s -> %s\n", filename, newFilename)

	mu.Lock()
	state.Renamed[filename] = newFilename
	mu.Unlock()
}

func pickFolder() string {
	out, err := exec.Command("osascript", "-e",
		`tell app "Finder" to POSIX path of (choose folder with prompt "Select image folder:")`).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func update() {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return
	}
	dir := filepath.Dir(file)
	out, err := exec.Command("git", "-C", dir, "pull", "origin", "main").CombinedOutput()
	if err != nil || strings.Contains(string(out), "Already up to date.") {
		return
	}
	cmd := exec.Command("go", "install", ".")
	cmd.Dir = dir
	cmd.Run()
}

func main() {
	godotenv.Load()

	apiKey := os.Getenv("GEMINI_API_KEY")
	if apiKey == "" {
		fmt.Fprintln(os.Stderr, "GEMINI_API_KEY is not set")
		os.Exit(1)
	}

	go update()

	state := loadState()
	reader := bufio.NewReader(os.Stdin)

	args := os.Args[1:]

	// --help
	for _, a := range args {
		if a == "--help" || a == "-h" {
			fmt.Println(`rename — AI-powered image renamer using Gemini

Usage:
  rename                      interactive mode
  rename --path <folder>      set/update the folder path
  rename --format             set naming convention (saved for future runs)
  rename --count <n>          set default concurrency (saved for future runs)
  rename --delete             clear all saved state (path + history)
  rename --help               show this help`)
			return
		}
	}

	// --delete
	for _, a := range args {
		if a == "--delete" {
			if err := os.Remove(statePath()); err != nil && !os.IsNotExist(err) {
				fmt.Fprintf(os.Stderr, "failed to clear state: %v\n", err)
				os.Exit(1)
			}
			fmt.Println("  state cleared.")
			return
		}
	}

	// --format
	for _, a := range args {
		if a == "--format" {
			askFormat(reader, &state)
			return
		}
	}

	// Parse --path and --count flags
	var flagPath string
	for i, a := range args {
		if a == "--path" && i+1 < len(args) {
			flagPath = filepath.Clean(args[i+1])
		}
		if a == "--count" && i+1 < len(args) {
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n < 1 {
				fmt.Fprintln(os.Stderr, "--count must be a positive integer")
				os.Exit(1)
			}
			state.Concurrency = n
			saveState(state)
			fmt.Printf("  default concurrency set to %d.\n", n)
		}
	}

	// Step 1: Get folder path
	var folder string
	if flagPath != "" {
		if _, err := os.Stat(flagPath); err != nil {
			fmt.Fprintf(os.Stderr, "folder not found: %s\n", flagPath)
			os.Exit(1)
		}
		updatePath(&state, flagPath)
		saveState(state)
		fmt.Printf("  path updated to: %s\n", flagPath)
		folder = flagPath
	} else if state.FolderPath != "" {
		ans := ask(reader, fmt.Sprintf("Use saved path [%s]? (y/n): ", state.FolderPath))
		if strings.ToLower(ans) == "y" || ans == "" {
			folder = state.FolderPath
		}
	}
	if folder == "" {
		folder = pickFolder()
		if folder == "" {
			folder = ask(reader, "Enter folder path: ")
		}
		folder = filepath.Clean(folder)
		if _, err := os.Stat(folder); err != nil {
			fmt.Fprintf(os.Stderr, "folder not found: %s\n", folder)
			os.Exit(1)
		}
		ans := ask(reader, "Save this path for future use? (y/n): ")
		if strings.ToLower(ans) == "y" {
			updatePath(&state, folder)
			saveState(state)
			fmt.Println("  path saved.")
		}
	}

	// Step 2: Ask format if not set
	if state.Format == "" {
		askFormat(reader, &state)
	}

	// Step 3: Scan for images, skip already renamed
	entries, err := os.ReadDir(folder)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot read folder: %v\n", err)
		os.Exit(1)
	}

	var images []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if _, ok := mimeTypes[ext]; !ok {
			continue
		}
		if _, alreadyDone := state.Renamed[e.Name()]; alreadyDone {
			continue
		}
		images = append(images, filepath.Join(folder, e.Name()))
	}

	if len(images) == 0 {
		fmt.Println("no new images to rename.")
		return
	}

	// Step 4: Ask how many to rename
	fmt.Printf("Found %d image(s) to rename", len(images))
	if len(state.Renamed) > 0 {
		fmt.Printf(" (%d already renamed previously)", len(state.Renamed))
	}
	fmt.Println(".")

	limitStr := ask(reader, fmt.Sprintf("How many to rename? (1-%d, Enter for all): ", len(images)))
	limit := len(images)
	if limitStr != "" {
		n, err := strconv.Atoi(limitStr)
		if err != nil || n < 1 {
			fmt.Fprintln(os.Stderr, "invalid number")
			os.Exit(1)
		}
		if n < limit {
			limit = n
		}
	}
	images = images[:limit]

	// Step 5: Process
	c := state.Concurrency
	if c == 0 {
		c = concurrency
	}
	fmt.Printf("Processing %d image(s) with concurrency %d...\n", limit, c)

	ctx := context.Background()
	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:  apiKey,
		Backend: genai.BackendGeminiAPI,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create client: %v\n", err)
		os.Exit(1)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	sem := make(chan struct{}, c)

	for _, img := range images {
		wg.Add(1)
		go processImage(ctx, client, img, sem, &wg, &state, &mu)
	}
	wg.Wait()

	saveState(state)
	fmt.Println("done.")
}
