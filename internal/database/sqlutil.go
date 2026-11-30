// Package database manages SQL connections, query parameter binding, CRUD execution, and schema introspection.
package database

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/elgs/gosqlcrud"
)

var (
	reSQLLabel = regexp.MustCompile(`(?i)^\-\-\s*@label\s*\:\s*(.+)\s*`)
	reSQLParam = regexp.MustCompile(`\?(.+?)\?|!(.+?)!`)
)

// ValuesToMap converts multi-value URL query maps into a flat parameter map,
// replacing occurrences of nullValue with nil.
func ValuesToMap(keyLowerCase bool, nullValue any, values ...map[string][]string) map[string]any {
	ret := make(map[string]any)
	for _, vs := range values {
		for k, v := range vs {
			var value any
			if len(v) >= 1 {
				value = v[0]
				if value == nullValue {
					value = nil
				}
			}

			key := k
			if keyLowerCase {
				key = strings.ToLower(k)
			}

			ret[key] = value
		}
	}

	return ret
}

// SQLNormalize strips empty lines and single-line SQL comments from sqlStr.
func SQLNormalize(sqlStr string) string {
	trimmed := strings.TrimSpace(sqlStr)
	var b strings.Builder

	for line := range strings.SplitSeq(trimmed, "\n") {
		lineTrimmed := strings.TrimSpace(line)
		if lineTrimmed != "" && !strings.HasPrefix(lineTrimmed, "--") {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}

	return b.String()
}

// SplitSQLLabel extracts an optional "-- @label: <name>" header line and returns
// the label and normalized SQL body.
func SplitSQLLabel(sqlString string) (label, sqlBody string) {
	normalizedInput := strings.TrimSpace(sqlString) + "\n"
	labelAndSQL := strings.SplitN(normalizedInput, "\n", 2)
	labelPart := labelAndSQL[0]
	sqlPart := labelAndSQL[1]

	if m := reSQLLabel.FindStringSubmatch(labelPart); len(m) >= 2 {
		return strings.TrimSpace(m[1]), strings.TrimSpace(SQLNormalize(sqlPart))
	}

	return "", strings.TrimSpace(SQLNormalize(normalizedInput))
}

// BuildOrderBy parses and validates comma-separated "column [ASC|DESC]" terms.
func BuildOrderBy(orderBy string) (string, error) {
	parts := strings.Split(orderBy, ",")
	for i, part := range parts {
		fields := strings.Fields(strings.TrimSpace(part))
		if len(fields) == 0 || len(fields) > 2 || !gosqlcrud.ValidIdentifier(fields[0]) {
			return "", fmt.Errorf("bad order_by %q", orderBy)
		}

		if len(fields) == 2 {
			direction := strings.ToUpper(fields[1])
			if direction != "ASC" && direction != "DESC" {
				return "", fmt.Errorf("bad order_by %q", orderBy)
			}
			fields[1] = direction
		}

		parts[i] = strings.Join(fields, " ")
	}

	return "ORDER BY " + strings.Join(parts, ", "), nil
}

// IsQuery reports whether sqlStr begins with a result-returning SQL keyword.
func IsQuery(sqlStr string) bool {
	sqlUpper := strings.ToUpper(strings.TrimSpace(sqlStr))
	return strings.HasPrefix(sqlUpper, "SELECT") ||
		strings.HasPrefix(sqlUpper, "SHOW") ||
		strings.HasPrefix(sqlUpper, "DESCRIBE") ||
		strings.HasPrefix(sqlUpper, "EXPLAIN") ||
		strings.HasPrefix(sqlUpper, "PRAGMA") ||
		strings.HasPrefix(sqlUpper, "WITH")
}

// ShouldExport reports whether sqlStr starts with an uppercase letter,
// indicating its result should be exported in script responses.
func ShouldExport(sqlStr string) bool {
	if len(sqlStr) == 0 {
		return false
	}

	first := []rune(sqlStr)[0]
	if !unicode.IsLetter(first) {
		return false
	}

	return unicode.IsUpper(first)
}

// ExtractIPAddressFromHost strips the port and IPv6 brackets from a host:port string.
func ExtractIPAddressFromHost(host string) string {
	ip, _, found := strings.CutLast(host, ":")
	if !found {
		ip = host
	}

	ip = strings.ReplaceAll(ip, "[", "")
	ip = strings.ReplaceAll(ip, "]", "")

	return ip
}

// ExtractSQLParameters rewrites both ?name? body parameters and !name! request
// metadata parameters into dialect-specific placeholders in text order.
// Metadata parameter names are returned with a leading "!" prefix.
func ExtractSQLParameters(sqlStr string, dbType gosqlcrud.DbType) (string, []string) {
	indexes := reSQLParam.FindAllStringSubmatchIndex(sqlStr, -1)
	if len(indexes) == 0 {
		return sqlStr, []string{}
	}

	params := make([]string, 0, len(indexes))
	var b strings.Builder
	lastIndex := 0

	for index, match := range indexes {
		if match[2] >= 0 {
			params = append(params, sqlStr[match[2]:match[3]])
		} else {
			params = append(params, "!"+sqlStr[match[4]:match[5]])
		}

		b.WriteString(sqlStr[lastIndex:match[0]])
		b.WriteString(gosqlcrud.GetPlaceHolder(index, dbType))
		lastIndex = match[1]
	}

	b.WriteString(sqlStr[lastIndex:])

	return b.String(), params
}
