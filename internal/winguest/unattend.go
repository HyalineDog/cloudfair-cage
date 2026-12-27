// Package winguest prepares and runs a Windows 11 guest on QEMU: an unattended
// install from Microsoft's own ISO, then OpenSSH so the workbench can reach it
// the way it reaches the Debian guest. It uses only devices Windows has inbox
// drivers for (NVMe disk, e1000e network, xHCI), so no driver disk is needed,
// and it runs on every host accelerator QEMU offers: WHPX (Windows, including
// Home), KVM (Linux) and HVF (Intel Mac).
package winguest

import (
	"bytes"
	"encoding/xml"
	"errors"
	"regexp"
	"text/template"
)

// Account is the local administrator the install creates. The password only
// covers the automatic first logon; the workbench signs in with the SSH key.
type Account struct {
	User     string
	Password string
	// ComputerName is at most 15 characters, letters, digits and hyphens.
	ComputerName string
	// Locale such as en-US or zh-CN; the install media must contain it.
	Locale string
	// ProductKey is left empty for evaluation media.
	ProductKey string
}

var (
	userPattern     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,19}$`)
	computerPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,14}$`)
	localePattern   = regexp.MustCompile(`^[a-z]{2,3}-[A-Z]{2}$`)
	keyPattern      = regexp.MustCompile(`^([A-Z0-9]{5}-){4}[A-Z0-9]{5}$`)
)

func (a Account) validate() error {
	switch {
	case !userPattern.MatchString(a.User):
		return errors.New("Windows 用户名无效")
	case len(a.Password) < 12 || len(a.Password) > 127:
		return errors.New("Windows 初始密码须为 12–127 个字符")
	case !computerPattern.MatchString(a.ComputerName):
		return errors.New("Windows 计算机名无效")
	case !localePattern.MatchString(a.Locale):
		return errors.New("Windows 语言区域无效")
	case a.ProductKey != "" && !keyPattern.MatchString(a.ProductKey):
		return errors.New("Windows 产品密钥格式无效")
	}
	return nil
}

func xmlText(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// Autounattend is the answer file Windows Setup reads from the root of a
// removable drive. windowsPE skips the hardware checks a VM without TPM or
// Secure Boot fails, wipes disk 0 and installs; oobeSystem creates the
// account, signs in once and runs setup.ps1 from the same drive.
func Autounattend(a Account) ([]byte, error) {
	if err := a.validate(); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	err := unattendTemplate.Execute(&out, map[string]string{
		"User":         xmlText(a.User),
		"Password":     xmlText(a.Password),
		"ComputerName": xmlText(a.ComputerName),
		"Locale":       xmlText(a.Locale),
		"ProductKey":   xmlText(a.ProductKey),
	})
	return out.Bytes(), err
}

var unattendTemplate = template.Must(template.New("autounattend").Parse(`<?xml version="1.0" encoding="utf-8"?>
<unattend xmlns="urn:schemas-microsoft-com:unattend" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State">
  <settings pass="windowsPE">
    <component name="Microsoft-Windows-International-Core-WinPE" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <SetupUILanguage><UILanguage>{{.Locale}}</UILanguage></SetupUILanguage>
      <InputLocale>{{.Locale}}</InputLocale>
      <SystemLocale>{{.Locale}}</SystemLocale>
      <UILanguage>{{.Locale}}</UILanguage>
      <UserLocale>{{.Locale}}</UserLocale>
    </component>
    <component name="Microsoft-Windows-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <RunSynchronous>
        <RunSynchronousCommand wcm:action="add"><Order>1</Order><Path>reg add HKLM\SYSTEM\Setup\LabConfig /v BypassTPMCheck /t REG_DWORD /d 1 /f</Path></RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add"><Order>2</Order><Path>reg add HKLM\SYSTEM\Setup\LabConfig /v BypassSecureBootCheck /t REG_DWORD /d 1 /f</Path></RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add"><Order>3</Order><Path>reg add HKLM\SYSTEM\Setup\LabConfig /v BypassRAMCheck /t REG_DWORD /d 1 /f</Path></RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add"><Order>4</Order><Path>reg add HKLM\SYSTEM\Setup\LabConfig /v BypassCPUCheck /t REG_DWORD /d 1 /f</Path></RunSynchronousCommand>
      </RunSynchronous>
      <DiskConfiguration>
        <Disk wcm:action="add">
          <DiskID>0</DiskID>
          <WillWipeDisk>true</WillWipeDisk>
          <CreatePartitions>
            <CreatePartition wcm:action="add"><Order>1</Order><Type>EFI</Type><Size>300</Size></CreatePartition>
            <CreatePartition wcm:action="add"><Order>2</Order><Type>MSR</Type><Size>16</Size></CreatePartition>
            <CreatePartition wcm:action="add"><Order>3</Order><Type>Primary</Type><Extend>true</Extend></CreatePartition>
          </CreatePartitions>
          <ModifyPartitions>
            <ModifyPartition wcm:action="add"><Order>1</Order><PartitionID>1</PartitionID><Format>FAT32</Format><Label>System</Label></ModifyPartition>
            <ModifyPartition wcm:action="add"><Order>2</Order><PartitionID>3</PartitionID><Format>NTFS</Format><Label>Windows</Label><Letter>C</Letter></ModifyPartition>
          </ModifyPartitions>
        </Disk>
      </DiskConfiguration>
      <ImageInstall>
        <OSImage>
          <InstallTo><DiskID>0</DiskID><PartitionID>3</PartitionID></InstallTo>
          {{- if not .ProductKey}}
          <InstallFrom><MetaData wcm:action="add"><Key>/IMAGE/INDEX</Key><Value>1</Value></MetaData></InstallFrom>
          {{- end}}
        </OSImage>
      </ImageInstall>
      <UserData>
        <AcceptEula>true</AcceptEula>
        {{- if .ProductKey}}
        <ProductKey><Key>{{.ProductKey}}</Key></ProductKey>
        {{- end}}
      </UserData>
    </component>
  </settings>
  <settings pass="specialize">
    <component name="Microsoft-Windows-Shell-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <ComputerName>{{.ComputerName}}</ComputerName>
    </component>
    <component name="Microsoft-Windows-Deployment" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <RunSynchronous>
        <RunSynchronousCommand wcm:action="add"><Order>1</Order><Path>reg add HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\OOBE /v BypassNRO /t REG_DWORD /d 1 /f</Path></RunSynchronousCommand>
      </RunSynchronous>
    </component>
  </settings>
  <settings pass="oobeSystem">
    <component name="Microsoft-Windows-International-Core" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <InputLocale>{{.Locale}}</InputLocale>
      <SystemLocale>{{.Locale}}</SystemLocale>
      <UILanguage>{{.Locale}}</UILanguage>
      <UserLocale>{{.Locale}}</UserLocale>
    </component>
    <component name="Microsoft-Windows-Shell-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <OOBE>
        <HideEULAPage>true</HideEULAPage>
        <HideOEMRegistrationScreen>true</HideOEMRegistrationScreen>
        <HideOnlineAccountScreens>true</HideOnlineAccountScreens>
        <HideWirelessSetupInOOBE>true</HideWirelessSetupInOOBE>
        <ProtectYourPC>3</ProtectYourPC>
      </OOBE>
      <UserAccounts>
        <LocalAccounts>
          <LocalAccount wcm:action="add">
            <Name>{{.User}}</Name>
            <Group>Administrators</Group>
            <Password><Value>{{.Password}}</Value><PlainText>true</PlainText></Password>
          </LocalAccount>
        </LocalAccounts>
      </UserAccounts>
      <AutoLogon>
        <Enabled>true</Enabled>
        <LogonCount>1</LogonCount>
        <Username>{{.User}}</Username>
        <Password><Value>{{.Password}}</Value><PlainText>true</PlainText></Password>
      </AutoLogon>
      <FirstLogonCommands>
        <SynchronousCommand wcm:action="add">
          <Order>1</Order>
          <CommandLine>powershell.exe -NoProfile -ExecutionPolicy Bypass -Command "foreach ($d in (Get-PSDrive -PSProvider FileSystem).Root) { if (Test-Path ($d + 'cage-guest.marker')) { &amp; ($d + 'setup.ps1') -Media $d; break } }"</CommandLine>
          <Description>Cage guest setup</Description>
        </SynchronousCommand>
      </FirstLogonCommands>
    </component>
  </settings>
</unattend>
`))
