package ingest

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

var errParseAHTime = errors.New("cannot parse Apple Health time")

type appleHealthSample struct {
	start, end time.Time
	value      string
}

const (
	maxAppleHealthXMLSize = 512 << 20
	maxAppleHealthRecords = 2_000_000

	ahSleepAnalysis = "HKCategoryTypeIdentifierSleepAnalysis"
	// iOS 16+ sleep values
	ahInBed      = "HKCategoryValueSleepAnalysisInBed"
	ahAsleepCore = "HKCategoryValueSleepAnalysisAsleepCore"
	ahAsleepDeep = "HKCategoryValueSleepAnalysisAsleepDeep"
	ahAsleepREM  = "HKCategoryValueSleepAnalysisAsleepREM"
	ahAwake      = "HKCategoryValueSleepAnalysisAwake"
	// Pre-iOS 16
	ahAsleep = "HKCategoryValueSleepAnalysisAsleep"
	// iOS 16+ stage unknown
	ahAsleepUnspecified = "HKCategoryValueSleepAnalysisAsleepUnspecified"
)

// ParseAppleHealthZip reads an Apple Health export ZIP file and extracts sleep records.
func ParseAppleHealthZip(zipPath string) ([]SleepRecord, error) {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("open zip: %w", err)
	}
	defer r.Close()

	for _, f := range r.File {
		if f.Name != "export.xml" && !strings.HasSuffix(f.Name, "/export.xml") {
			continue
		}
		if f.UncompressedSize64 > maxAppleHealthXMLSize {
			return nil, fmt.Errorf("%w: export.xml exceeds %d MiB", ErrInvalidFile, maxAppleHealthXMLSize>>20)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open export.xml: %w", err)
		}
		records, err := parseAppleHealthXMLLimited(rc)
		_ = rc.Close()
		return records, err
	}

	return nil, fmt.Errorf("%w: export.xml not found in zip", ErrInvalidFile)
}

// ParseAppleHealthXML reads an Apple Health export.xml directly.
func ParseAppleHealthXML(r io.Reader) ([]SleepRecord, error) {
	return parseAppleHealthXMLLimited(r)
}

// ParseAppleHealthFile opens and parses an Apple Health export file.
// Supports both .zip and .xml files.
func ParseAppleHealthFile(path string) ([]SleepRecord, error) {
	if strings.HasSuffix(strings.ToLower(path), ".zip") {
		return ParseAppleHealthZip(path)
	}
	f, err := os.Open(path) //nolint:gosec // path validated by caller
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseAppleHealthXMLLimited(f)
}

func parseAppleHealthXMLLimited(r io.Reader) ([]SleepRecord, error) {
	limited := &io.LimitedReader{R: r, N: maxAppleHealthXMLSize + 1}
	records, err := parseAppleHealthXML(limited)
	if limited.N == 0 {
		return nil, fmt.Errorf("%w: export.xml exceeds %d MiB", ErrInvalidFile, maxAppleHealthXMLSize>>20)
	}
	return records, err
}

func parseAppleHealthXML(r io.Reader) ([]SleepRecord, error) {
	decoder := xml.NewDecoder(r)
	recordCount := 0
	var samples []appleHealthSample
	seenSleepRecords := make(map[string]struct{})

	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse XML: %w", err)
		}

		se, ok := token.(xml.StartElement)
		if !ok || se.Name.Local != "Record" {
			continue
		}
		recordCount++
		if recordCount > maxAppleHealthRecords {
			return nil, fmt.Errorf("%w: export.xml contains too many records", ErrInvalidFile)
		}

		var kind, value, startDate, endDate string
		for _, attr := range se.Attr {
			switch attr.Name.Local {
			case "type":
				kind = attr.Value
			case "value":
				value = attr.Value
			case "startDate":
				startDate = attr.Value
			case "endDate":
				endDate = attr.Value
			}
		}

		if kind != ahSleepAnalysis {
			continue
		}
		switch value {
		case ahInBed, ahAsleepCore, ahAsleepDeep, ahAsleepREM, ahAwake, ahAsleep, ahAsleepUnspecified:
		default:
			continue
		}
		identity := value + "\x00" + startDate + "\x00" + endDate
		if _, duplicate := seenSleepRecords[identity]; duplicate {
			continue
		}
		seenSleepRecords[identity] = struct{}{}

		start, err := parseAHTime(startDate)
		if err != nil {
			continue
		}
		end, err := parseAHTime(endDate)
		if err != nil || !validSleepInterval(start, end) {
			continue
		}
		samples = append(samples, appleHealthSample{start, end, value})
	}
	return appleHealthSessions(samples), nil
}

func appleHealthSessions(samples []appleHealthSample) []SleepRecord {
	// Sleep stages and their in-bed container can overlap. A gap between
	// samples ends a session, even when the next one starts on the same night.
	slices.SortStableFunc(samples, func(a, b appleHealthSample) int { return a.start.Compare(b.start) })
	var records []SleepRecord
	var session SleepRecord
	var inBed bool
	finish := func() {
		session.DurationMinutes = session.DeepMinutes + session.REMMinutes + session.LightMinutes
		if session.DurationMinutes == 0 && inBed {
			session.DurationMinutes = int(session.SleepEnd.Sub(session.SleepStart).Minutes())
		}
		if session.DurationMinutes > 0 {
			session.IsNap = LikelyNap(session.SleepStart, session.SleepEnd)
			records = append(records, session)
		}
	}
	for _, sample := range samples {
		if session.Source == "" || sample.start.After(session.SleepEnd) {
			finish()
			session = SleepRecord{Date: SleepNightDate(sample.start), SleepStart: sample.start, Source: SourceAppleHealth}
			inBed = false
		}
		if sample.end.After(session.SleepEnd) {
			session.SleepEnd = sample.end
		}

		mins := int(sample.end.Sub(sample.start).Minutes())
		switch sample.value {
		case ahAsleepDeep:
			session.DeepMinutes += mins
		case ahAsleepREM:
			session.REMMinutes += mins
		case ahAsleepCore, ahAsleep, ahAsleepUnspecified:
			session.LightMinutes += mins
		case ahAwake:
			session.AwakeMinutes += mins
		case ahInBed:
			inBed = true
		}
	}
	finish()
	return records
}

func parseAHTime(s string) (time.Time, error) {
	formats := []string{
		"2006-01-02 15:04:05 -0700",
		time.RFC3339,
		"2006-01-02T15:04:05",
	}
	t, err := parseTimeLayouts(s, formats)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %s", errParseAHTime, s)
	}
	return t, nil
}
